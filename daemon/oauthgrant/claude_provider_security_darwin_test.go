//go:build darwin && cgo && claude_native_refresh_proof

package oauthgrant

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
)

// Evaluation only: all item data passes through the same Apple tool identity
// used by Claude. Credential argv and possible dialogs are accepted for this
// candidate; neither a no-dialog guarantee nor strict update-only is claimed.
type providerSecurityFixture struct {
	path    string
	profile claudecredentials.Profile
}

var errProviderSecurityPath = errors.New("owned temporary Keychain must exist as a regular file at an absolute path")

type providerSecurityExit int

func (e providerSecurityExit) Error() string {
	return fmt.Sprintf("security fixture operation failed: exit status %d", int(e))
}

func (s providerSecurityFixture) run(arguments ...string) ([]byte, error) {
	// Disk/caller validation: security can silently use the default Keychain
	// when an explicit path is missing. Never submit such a fixture operation.
	info, err := os.Lstat(s.path)
	if err != nil || !filepath.IsAbs(s.path) || !info.Mode().IsRegular() {
		return nil, errProviderSecurityPath
	}
	cmd := exec.CommandContext(context.Background(), "/usr/bin/security", append(arguments, s.path)...)
	// Nil stdin is the null device. Never forward stderr or format cmd/Args:
	// argv deliberately contains synthetic credentials, and output may too.
	cmd.Stderr = io.Discard
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, providerSecurityExit(exit.ExitCode())
		}
		return nil, errors.New("could not execute security fixture operation")
	}
	return output.Bytes(), nil
}

func (s providerSecurityFixture) read() ([]byte, error) {
	output, err := s.run("find-generic-password", "-a", s.profile.Account, "-s", s.profile.Service, "-w")
	if err != nil {
		return nil, err
	}
	return providerSecurityPayload(output)
}

func providerSecurityPayload(output []byte) ([]byte, error) {
	// security appends exactly one newline; it prints non-ASCII secrets as
	// bare hex. JSON cannot itself consist entirely of hex digits.
	body := bytes.TrimSuffix(output, []byte{'\n'})
	if json.Valid(body) {
		return body, nil
	}
	decoded, err := hex.DecodeString(string(body))
	if err != nil || !json.Valid(decoded) {
		return nil, errors.New("security fixture returned malformed credential JSON")
	}
	return decoded, nil
}

func (s providerSecurityFixture) write(payload []byte) error {
	// Caller validation: only complete synthetic JSON is a candidate payload.
	if !json.Valid(payload) {
		return errors.New("security fixture write requires valid JSON")
	}
	_, err := s.run("add-generic-password", "-U", "-a", s.profile.Account, "-s", s.profile.Service, "-w", string(payload))
	return err
}

func newProviderSecurityFixture(t *testing.T) providerSecurityFixture {
	t.Helper()
	root := t.TempDir()
	directory := filepath.Join(root, "Library", "Keychains")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "shared-tool.keychain-db")
	// Native setup creates/deletes only the empty owned Keychain. It never
	// seeds, reads or updates item data, nor changes the search list.
	if err := grantKeychainFixture(path, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := grantKeychainFixture(path, false); err != nil {
			t.Error(err)
		}
	})
	version, err := providerMetadataFixtureVersion(path)
	if err != nil || version != 0x200 {
		t.Fatal("owned shared-tool Keychain must use partitioned format 0x200")
	}
	return providerSecurityFixture{path: path, profile: claudecredentials.Profile{Directory: root, Service: "distributed-owned-shared-tool-proof", Account: "synthetic"}}
}

func TestProviderSecurityToolRoundTrip(t *testing.T) {
	// This process-boundary fixture is the evaluation subject, not a complete
	// daemon/Claude/provider e2e proof. Live interoperability remains gated.
	for _, test := range []struct{ name, sibling string }{
		{"ascii", `plain \" quote \\ slash`},
		{"unicode", `日本語 café \" quote \\ slash`},
		{"large", strings.Repeat("synthetic-padding-", 512)},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newProviderSecurityFixture(t)
			if _, err := s.read(); err != providerSecurityExit(44) {
				t.Fatal("empty owned Keychain did not return real security exit status 44")
			}
			original := []byte(`{"claudeAiOauth":{"accessToken":"synthetic-access","refreshToken":"synthetic-refresh","expiresAt":1,"extra":true},"sibling":"` + test.sibling + `"}`)
			if test.name == "large" && len(original) <= 4096 {
				t.Fatal("large synthetic payload must exceed the interactive stdin line limit")
			}
			// -U creates the absent item: the approved candidate is an upsert.
			if err := s.write(original); err != nil {
				t.Fatal(err)
			}
			baseline, err := readProviderMetadataAt(s.path, s.profile)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(baseline.partitions, "apple-tool:") {
				t.Fatal("tool-created fixture must contain Apple tool partition membership")
			}
			decoy := s
			decoy.profile.Account = "synthetic-other-account"
			if err := decoy.write([]byte(`{"unrelated":true}`)); err != nil {
				t.Fatal(err)
			}
			for cycle := range 3 {
				expected := original
				if cycle > 0 {
					expected = bytes.ReplaceAll(original, []byte("synthetic-access"), []byte("synthetic-access-"+strconv.Itoa(cycle)))
					expected = bytes.ReplaceAll(expected, []byte("synthetic-refresh"), []byte("synthetic-refresh-"+strconv.Itoa(cycle)))
					expected = bytes.ReplaceAll(expected, []byte(`"expiresAt":1`), []byte(`"expiresAt":`+strconv.Itoa(cycle+1)))
					if err := s.write(expected); err != nil {
						t.Fatal(err)
					}
				}
				actual, err := s.read()
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(actual, expected) {
					t.Fatal("shared-tool synthetic JSON round trip changed payload bytes")
				}
				checkProviderPreserved(t, original, actual, false)
				checkProviderPreserved(t, original, actual, true)
				current, err := readProviderMetadataAt(s.path, s.profile)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("shared-tool cycle=%d identity-preserved=%t policy-preserved=%t partition-membership-changed=%t before-count=%d after-count=%d", cycle, baseline.identity == current.identity, baseline.policy == current.policy, !slices.Equal(baseline.partitions, current.partitions), len(baseline.partitions), len(current.partitions))
				if baseline.identity != current.identity || baseline.policy != current.policy {
					t.Fatal("shared-tool read/update changed persistent identity or full ACL policy")
				}
			}
			other, err := decoy.read()
			if err != nil || !bytes.Equal(other, []byte(`{"unrelated":true}`)) {
				t.Fatal("shared-tool update changed another account's item")
			}
		})
	}
}

func TestProviderSecurityToolMissingPath(t *testing.T) {
	s := providerSecurityFixture{path: filepath.Join(t.TempDir(), "missing.keychain-db"), profile: claudecredentials.Profile{Service: "distributed-owned-shared-tool-proof", Account: "synthetic"}}
	if _, err := s.read(); !errors.Is(err, errProviderSecurityPath) {
		t.Fatal("missing owned Keychain read was not refused before tool execution")
	}
	if err := s.write([]byte(`{}`)); !errors.Is(err, errProviderSecurityPath) {
		t.Fatal("missing owned Keychain write was not refused before tool execution")
	}
}

func TestProviderSecurityToolOutputDecoding(t *testing.T) {
	for _, payload := range [][]byte{[]byte(`{"ascii":"quote\"slash\\"}`), []byte("{\"unicode\":\"日本語\"}\n")} {
		for _, output := range [][]byte{append(bytes.Clone(payload), '\n'), []byte(hex.EncodeToString(payload) + "\n")} {
			actual, err := providerSecurityPayload(output)
			if err != nil || !bytes.Equal(actual, payload) {
				t.Fatal("security output decoder did not preserve JSON and its own trailing newline")
			}
		}
	}
	if _, err := providerSecurityPayload([]byte("private-invalid-output\n")); err == nil || strings.Contains(err.Error(), "private-invalid-output") {
		t.Fatal("malformed security output was accepted or exposed")
	}
}
