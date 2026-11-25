//go:build opencodev2

package opencode_test

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfficialStandaloneArchives(t *testing.T) {
	for _, target := range []string{"linux-x64-baseline", "linux-arm64", "linux-x64-baseline-musl", "linux-arm64-musl", "darwin-x64-baseline", "darwin-arm64"} {
		t.Run(target, func(t *testing.T) {
			output, err := script(t, `opencode_artifact "$1"; printf '%s\n%s\n' "$OPENCODE_URL" "$OPENCODE_SHA256"`, target)
			if err != nil {
				t.Fatalf("resolve official archive: %v: %s", err, output)
			}
			fields := strings.Fields(string(output))
			if len(fields) != 2 {
				t.Fatalf("archive URL and digest: %s", output)
			}
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fields[0], nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := response.Body.Close(); err != nil {
					t.Errorf("close official archive: %v", err)
				}
			}()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("download %s: HTTP %d", target, response.StatusCode)
			}
			digest := sha256.New()
			if _, err := io.Copy(digest, response.Body); err != nil {
				t.Fatal(err)
			}
			if actual := fmt.Sprintf("%x", digest.Sum(nil)); actual != fields[1] {
				t.Fatalf("%s SHA256 = %s, want %s", target, actual, fields[1])
			}
		})
	}
}

func TestOfficialStandaloneBinary(t *testing.T) {
	binary := os.Getenv("OPENCODE_V2_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("OPENCODE_V2_BINARY must name the checksum-pinned standalone binary; run make opencode-v2-proof")
	}
	info, err := os.Lstat(binary)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("standalone binary must be a regular file: %v", err)
	}
	command := exec.CommandContext(t.Context(), binary, "--version")
	command.Env = []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}
	output, err := command.CombinedOutput()
	if err != nil || string(output) != "opencode v2.2.6\n" {
		t.Fatalf("official binary version: %v: %s", err, output)
	}
}
