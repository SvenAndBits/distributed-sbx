//go:build darwin && cgo && claude_native_cli_proof

package claudecredentials

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This separately selected proof needs explicit consent because the real CLI
// has no temporary-Keychain selector. It never reads an existing credential:
// both Claude directory overrides select one fresh, metadata-checked profile.
func TestNativeClaudeKeychainInstalledCLI(t *testing.T) {
	if os.Getenv("DISTRIBUTED_CLAUDE_NATIVE_CLI_PROOF") != "1" {
		t.Fatal("set DISTRIBUTED_CLAUDE_NATIVE_CLI_PROOF=1 to authorize one synthetic login-Keychain item and its cleanup")
	}
	cli := os.Getenv("DISTRIBUTED_CLAUDE_NATIVE_CLI")
	if !filepath.IsAbs(cli) {
		t.Fatal("DISTRIBUTED_CLAUDE_NATIVE_CLI must name the installed Claude executable by absolute path")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	keychain, err := defaultUsageKeychainPathFixture()
	if err != nil {
		t.Fatal(err)
	}
	// Scope validation: approval covers the login Keychain, not another default.
	if base := filepath.Base(keychain); base != "login.keychain-db" && base != "login.keychain" {
		t.Fatal("default Keychain is not the login Keychain; no item was created")
	}
	dir := t.TempDir()
	profileDir := filepath.Join(dir, "claude-profile")
	if err := os.Mkdir(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Keep the real HOME for macOS's user security session. All Claude config,
	// native credential and fallback-file paths are explicitly profile-scoped.
	env := []string{
		"HOME=" + account.HomeDir, "USER=" + account.Username,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=en_US.UTF-8", "TERM=dumb",
		"CLAUDE_CONFIG_DIR=" + profileDir,
		"CLAUDE_SECURESTORAGE_CONFIG_DIR=" + profileDir,
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "DISABLE_AUTOUPDATER=1",
	}
	profile, err := ResolveProfile(account.HomeDir, env, account.Username)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nativeIdentity("", profile); !nativeFailureIs(err, Missing) {
		t.Fatalf("metadata-only preexistence check did not establish absence; aborting: %v", err)
	}
	// auth status also checks Claude's profile-scoped legacy API-key service.
	// Establish its absence without reading a possibly preexisting API key.
	apiProfile := Profile{Service: strings.Replace(profile.Service, "-credentials", "", 1), Account: profile.Account}
	if _, err := nativeIdentity("", apiProfile); !nativeFailureIs(err, Missing) {
		t.Fatalf("profile API-key service already exists or is inaccessible; aborting: %v", err)
	}
	searchList := runProofTool(t, nil, "/usr/bin/security", "list-keychains", "-d", "user")
	t.Cleanup(func() {
		after := runProofTool(t, nil, "/usr/bin/security", "list-keychains", "-d", "user")
		if !bytes.Equal(searchList, after) {
			t.Error("operator Keychain search list changed")
		}
	})
	version := strings.TrimSpace(string(runProofTool(t, env, cli, "--version")))
	if !strings.HasPrefix(version, "2.1.319 ") {
		t.Fatalf("this source-reviewed proof requires installed Claude 2.1.319, got %q", version)
	}
	t.Logf("installed CLI: %s", version)
	t.Logf("owned profile: %s; service: %s; account: %s", profileDir, profile.Service, profile.Account)
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		t.Fatal(err)
	}
	nonce := hex.EncodeToString(nonceBytes)
	// A future expiry and no refresh token keep this an offline storage proof.
	grant, err := json.Marshal(struct {
		AccessToken string   `json:"accessToken"`
		ExpiresAt   int64    `json:"expiresAt"`
		Scopes      []string `json:"scopes"`
	}{"synthetic-" + nonce, time.Now().Add(time.Hour).UnixMilli(), []string{"user:inference", "user:profile"}})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := json.Marshal(map[string]json.RawMessage{
		"claudeAiOauth":          grant,
		"distributedNativeProof": json.RawMessage(`"` + nonce + `"`),
		"unrelated":              json.RawMessage(`{"preserved":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	k := Keychain{path: keychain}
	// The external tool returns no atomic reference. A random, proof-only generic
	// attribute binds recovery to this allocation if the first identity lookup
	// fails. Normal initialization adds no marker; no credential readback is used.
	ownership := "distributed-native-proof-" + nonce
	var owned []byte
	t.Cleanup(func() {
		if err := deleteOwnedProofItem(keychain, profile, ownership, owned); err != nil {
			t.Errorf("delete owned synthetic item: %v; service=%s account=%s Keychain=%s", err, profile.Service, profile.Account, keychain)
			return
		}
		if _, err := nativeIdentity(keychain, profile); !nativeFailureIs(err, Missing) {
			t.Errorf("owned synthetic item remains after cleanup: %v", err)
		} else {
			t.Log("owned synthetic Keychain item deleted")
		}
	})
	err = k.initializeNative(profile, initial, ownership)
	if err != nil {
		if _, absent := nativeIdentity(keychain, profile); !nativeFailureIs(absent, Missing) {
			t.Errorf("failed creation did not leave the allocated service absent: %v", absent)
		} else {
			t.Log("failed creation left no synthetic item")
		}
		t.Fatal(err)
	}
	owned, err = proofOwnedIdentityFixture(keychain, profile, ownership)
	if err != nil {
		t.Fatalf("retain initialized synthetic item metadata: %v", err)
	}
	if !bytes.Equal(readProofSecurityItem(t, keychain, profile), initial) {
		t.Fatal("native security tool could not read the created synthetic credential unchanged")
	}
	t.Log("native security tool read the created synthetic item")
	status := runProofTool(t, env, cli, "auth", "status", "--json")
	var auth struct {
		LoggedIn   bool   `json:"loggedIn"`
		AuthMethod string `json:"authMethod"`
	}
	if json.Unmarshal(status, &auth) != nil || !auth.LoggedIn || auth.AuthMethod != "claude.ai" {
		t.Fatalf("real installed CLI did not recognize the synthetic Keychain credential: %s", proofToolDiagnostic(status, nil))
	}
	t.Log("real auth status recognized synthetic Keychain OAuth; provider validity was not tested")
	env = append(env, "MCP_CLIENT_SECRET=synthetic-client-secret-"+nonce)
	runProofTool(t, env, cli, "mcp", "add", "--scope", "user", "--transport", "http", "--client-id", "synthetic-client", "--client-secret", "proof-server", "http://127.0.0.1:1/mcp")
	updated := readProofSecurityItem(t, keychain, profile)
	before, after := mustProofFields(t, initial), mustProofFields(t, updated)
	for field, value := range before {
		var a, b bytes.Buffer
		if json.Compact(&a, value) != nil || json.Compact(&b, after[field]) != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
			t.Fatalf("real CLI update did not preserve synthetic field %s", field)
		}
	}
	var clients map[string]struct {
		ClientSecret string `json:"clientSecret"`
	}
	if json.Unmarshal(after["mcpOAuthClientConfig"], &clients) != nil || len(clients) != 1 {
		t.Fatal("real CLI did not store exactly one synthetic client-secret entry")
	}
	for _, client := range clients {
		if client.ClientSecret != "synthetic-client-secret-"+nonce {
			t.Fatal("real CLI stored an unexpected synthetic client secret")
		}
	}
	identity, err := proofIdentityFixture(keychain, profile)
	if err != nil || !bytes.Equal(identity, owned) {
		t.Fatalf("real CLI did not update the same native item: %v", err)
	}
	if _, err := os.Stat(filepath.Join(profileDir, ".credentials.json")); !os.IsNotExist(err) {
		t.Fatal("proof encountered a credential-file fallback instead of exclusive Keychain storage")
	}
	t.Log("real mcp add read/merged/updated the same native item and preserved unrelated fields")
}

func mustProofFields(t *testing.T, data []byte) map[string]json.RawMessage {
	t.Helper()
	fields, err := object(data)
	if err != nil {
		t.Fatal("synthetic proof document was not a JSON object")
	}
	return fields
}

func runProofTool(t *testing.T, env []string, executable string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = env
	cmd.Dir = os.TempDir()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("synthetic proof command %s failed; %s", filepath.Base(executable), proofToolDiagnostic(output, stderr.Bytes()))
	}
	return output
}

func readProofSecurityItem(t *testing.T, path string, profile Profile) []byte {
	t.Helper()
	item, err := NewKeychain(path).ReadNative(profile)
	if err != nil {
		t.Fatal(err)
	}
	return item.Payload()
}

// This is a metadata-only diagnostic, not native creation-policy acceptance.
// Apple securityd skips partition enforcement for older database formats;
// passing a temporary-Keychain ACL comparison does not prove login-store access.
func TestNativeClaudeProofStoreFormat(t *testing.T) {
	k, _ := nativeFixture(t)
	temporary, err := proofKeychainVersionFixture(k.path)
	if err != nil {
		t.Fatal(err)
	}
	path, err := defaultUsageKeychainPathFixture()
	if err != nil {
		t.Fatal(err)
	}
	defaultVersion, err := proofKeychainVersionFixture(path)
	if err != nil {
		t.Fatal(err)
	}
	// CommonBlob::version_partition in Apple's OSX/libsecurityd/lib/ssblob.h.
	const partitionedFormat = 0x200
	t.Logf("temporary Keychain format=%#x partition-capable=%t; default Keychain format=%#x partition-capable=%t", temporary, temporary >= partitionedFormat, defaultVersion, defaultVersion >= partitionedFormat)
}

func TestNativeClaudeProofPartitionedCreationBounded(t *testing.T) {
	searchList := runProofTool(t, nil, "/usr/bin/security", "list-keychains", "-d", "user")
	t.Cleanup(func() {
		if after := runProofTool(t, nil, "/usr/bin/security", "list-keychains", "-d", "user"); !bytes.Equal(searchList, after) {
			t.Error("operator Keychain search list changed")
		}
	})
	paths := make([]string, 2)
	for i := range paths {
		// CommonBlob::pathInHomeLibraryKeychains uses the /Library/Keychains
		// path component, not the actual home directory. This selects the modern
		// format in a disposable directory without touching the user's stores.
		dir := filepath.Join(t.TempDir(), "Library", "Keychains")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "synthetic.keychain-db")
		if err := createUsageKeychainFixture(path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := deleteUsageKeychainFixture(path); err != nil {
				t.Error(err)
			}
		})
		version, err := proofKeychainVersionFixture(path)
		if err != nil || version != 0x200 { // CommonBlob::version_partition.
			t.Fatalf("partitioned temporary store required: format=%#x error=%v", version, err)
		}
		paths[i] = path
	}
	runNativeCorrectionChild(t, "TestNativeClaudeProofPartitionedCreationChild", []string{
		"DISTRIBUTED_PROOF_PARTITION_NATIVE=" + paths[0],
		"DISTRIBUTED_PROOF_PARTITION_TOOL=" + paths[1],
	})
}

func TestNativeClaudeProofPartitionedCreationChild(t *testing.T) {
	path := os.Getenv("DISTRIBUTED_PROOF_PARTITION_NATIVE")
	// Only the bounded parent supplies these two owned temporary stores.
	if path == "" {
		return
	}
	toolPath := os.Getenv("DISTRIBUTED_PROOF_PARTITION_TOOL")
	profile := Profile{Service: "distributed-native-partition-proof", Account: "synthetic"}
	payload := []byte(`{"synthetic":"partition-proof-secret"}`)
	if err := NewKeychain(toolPath).writeFixture(profile.Service, profile.Account, payload); err != nil {
		t.Fatal(err)
	}
	if err := (Keychain{path: path}).InitializeNative(profile, payload); err != nil {
		t.Fatal(err)
	}
	partitions := make([][]byte, 2)
	for i, store := range []string{path, toolPath} {
		acl, err := aclUsageKeychainFixture(store, profile.Service, profile.Account)
		if err != nil {
			t.Fatal(err)
		}
		partition, err := proofPartitionFixture(acl)
		if err != nil {
			t.Fatalf("partition ACL required in synthetic modern store: %v", err)
		}
		partitions[i], err = hex.DecodeString(string(partition))
		if err != nil {
			t.Fatal("native partition ACL description was not hexadecimal metadata")
		}
		t.Logf("synthetic creator %d partition metadata: %s", i, partitions[i])
	}
	if !bytes.Equal(readProofSecurityItem(t, toolPath, profile), payload) {
		t.Fatal("security-created synthetic item read precondition failed")
	}
	if !bytes.Equal(partitions[0], partitions[1]) {
		t.Fatal("initializer did not reproduce the native tool's partition policy")
	}
	// Keep this real interoperability assertion: an ACL-only match in an old
	// temporary store must not hide failure in a partitioned store.
	if !bytes.Equal(readProofSecurityItem(t, path, profile), payload) {
		t.Fatal("security could not read the native-created synthetic item unchanged")
	}
}

// Called only for a newly allocated, preexistence-checked synthetic item.
func deleteProofItem(path string, profile Profile, owned []byte) error {
	return deleteProofIdentity(path, profile, owned, "")
}

func deleteProofIdentity(path string, profile Profile, owned []byte, ownership string) error {
	if err := validateToolTarget(path, profile); err != nil {
		return err
	}
	// Caller validation: an unknown creation identity never authorizes deletion.
	if len(owned) == 0 {
		return fmt.Errorf("missing owned synthetic identity; refusing cleanup")
	}
	current, err := proofIdentityFixture(path, profile)
	if err != nil {
		return fmt.Errorf("locate owned synthetic item for cleanup: %w", err)
	}
	// Refuse cleanup if replacement is observed before the tool's attribute delete.
	if !bytes.Equal(current, owned) {
		return fmt.Errorf("synthetic item identity changed; refusing cleanup")
	}
	// Native creation trusts security, not this Go executable, for deletion.
	// Pin all selector attributes and the owning store. This synchronous write
	// waits for definitive completion; no ACL or search-list change is needed.
	args := []string{"delete-generic-password", "-a", profile.Account, "-s", profile.Service}
	if ownership != "" { // Keep allocation provenance in the tool's own selector.
		args = append(args, "-G", ownership)
	}
	args = append(args, path)
	cmd := exec.CommandContext(context.Background(), "/usr/bin/security", args...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("security delete owned synthetic item: %w", err)
	}
	return nil
}

func deleteOwnedProofItem(path string, profile Profile, ownership string, owned []byte) error {
	// Caller validation: missing capture never permits service/account-only
	// recovery. Require the random marker assigned before this proof's add.
	if ownership == "" {
		return fmt.Errorf("missing synthetic allocation marker; refusing cleanup")
	}
	reference, err := proofOwnedIdentityFixture(path, profile, ownership)
	if nativeFailureIs(err, Missing) && len(owned) == 0 {
		return nil // This allocation is absent; never select an unmarked item.
	}
	if err != nil {
		return fmt.Errorf("locate marked synthetic allocation for cleanup: %w", err)
	}
	if len(owned) != 0 && !bytes.Equal(reference, owned) {
		return fmt.Errorf("marked synthetic identity changed; refusing cleanup")
	}
	// Recheck persistent identity before security's exact attribute delete. This
	// detects observed replacement; it is not cross-process compare-and-delete.
	return deleteProofIdentity(path, profile, reference, ownership)
}

func TestNativeClaudeProofCleanupBounded(t *testing.T) {
	k, service := nativeFixture(t)
	runNativeCorrectionChild(t, "TestNativeClaudeProofCleanupChild", []string{
		"DISTRIBUTED_PROOF_CLEANUP_PATH=" + k.path,
		"DISTRIBUTED_PROOF_CLEANUP_SERVICE=" + service,
	})
}

func TestNativeClaudeProofCleanupChild(t *testing.T) {
	path := os.Getenv("DISTRIBUTED_PROOF_CLEANUP_PATH")
	// Only the bounded parent supplies its owned temporary Keychain.
	if path == "" {
		return
	}
	profile := Profile{Service: os.Getenv("DISTRIBUTED_PROOF_CLEANUP_SERVICE"), Account: "synthetic-proof"}
	k := Keychain{path: path}
	t.Run("initial-capture-failed", func(t *testing.T) {
		ownership := fmt.Sprintf("distributed-proof-%x", randomUsageFixtureID(t))
		t.Cleanup(func() {
			if err := deleteOwnedProofItem(path, profile, ownership, nil); err != nil {
				t.Error(err)
			}
		})
		if err := k.initializeNative(profile, []byte(`{"synthetic":"secret-token"}`), ownership); err != nil {
			t.Fatal(err)
		}
		// Simulate a failed first capture. Recovery selects the allocation marker,
		// not an arbitrary identity currently sharing its service and account.
		missing := Profile{Service: profile.Service + "-missing", Account: profile.Account}
		if _, err := proofOwnedIdentityFixture(path, missing, ownership); !nativeFailureIs(err, Missing) {
			t.Fatalf("initial capture failure precondition did not fail: %v", err)
		}
		if err := deleteOwnedProofItem(path, profile, "unrelated-marker", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := proofOwnedIdentityFixture(path, profile, ownership); err != nil {
			t.Fatalf("unrelated marker removed the allocation: %v", err)
		}
	})
	if _, err := proofIdentityFixture(path, profile); !nativeFailureIs(err, Missing) {
		t.Fatalf("marked cleanup after capture failure left an item: %v", err)
	}
	t.Run("marked-captured-identity", func(t *testing.T) {
		ownership := fmt.Sprintf("distributed-proof-%x", randomUsageFixtureID(t))
		if err := k.initializeNative(profile, []byte(`{}`), ownership); err != nil {
			t.Fatal(err)
		}
		reference, err := proofOwnedIdentityFixture(path, profile, ownership)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := deleteOwnedProofItem(path, profile, ownership, reference); err != nil {
				t.Error(err)
			}
		})
		wrong := append([]byte(nil), reference...)
		wrong[0] ^= 1
		if err := deleteOwnedProofItem(path, profile, ownership, wrong); err == nil {
			t.Fatal("marked cleanup accepted a mismatched captured identity")
		}
	})
	if _, err := proofIdentityFixture(path, profile); !nativeFailureIs(err, Missing) {
		t.Fatalf("marked captured-identity cleanup left an item: %v", err)
	}
	t.Run("post-capture-metadata-error", func(t *testing.T) {
		owned := initializeProofIdentity(t, k, profile, []byte(`{"synthetic":"secret-token"}`))
		t.Cleanup(func() {
			if err := deleteProofItem(path, profile, owned); err != nil {
				t.Error(err)
			}
		})
		// A later lookup fails, but cleanup retains the earlier captured identity.
		// This does not claim atomic ownership across external-tool creation.
		missing := Profile{Service: profile.Service + "-missing", Account: profile.Account}
		if _, err := proofIdentityFixture(path, missing); !nativeFailureIs(err, Missing) {
			t.Fatalf("expected post-create metadata lookup failure: %v", err)
		}
	})
	if _, err := proofIdentityFixture(path, profile); !nativeFailureIs(err, Missing) {
		t.Fatalf("cleanup after metadata error left an item: %v", err)
	}
	owned := initializeProofIdentity(t, k, profile, []byte(`{"synthetic":"secret-token"}`))
	t.Cleanup(func() {
		if err := deleteProofItem(path, profile, owned); err != nil {
			t.Error(err)
		}
	})
	current, err := proofIdentityFixture(path, profile)
	if err != nil || !bytes.Equal(current, owned) {
		t.Fatalf("created identity differs from metadata-selected identity: %v", err)
	}
	wrong := append([]byte(nil), owned...)
	wrong[0] ^= 1
	for _, identity := range [][]byte{nil, wrong} {
		if err := deleteProofItem(path, profile, identity); err == nil {
			t.Fatal("cleanup accepted unknown or mismatched identity")
		}
		current, err := proofIdentityFixture(path, profile)
		if err != nil || !bytes.Equal(current, owned) {
			t.Fatalf("refused cleanup changed the item: %v", err)
		}
	}
	testNativeClaudeProofCleanupCases(t)
}

// Keep every native cleanup case inside the bounded child, including the
// independently added unrelated-account and unrelated-Keychain assertions.
func testNativeClaudeProofCleanupCases(t *testing.T) {
	for _, capture := range []string{"retained", "later-capture-failed", "different-identity"} {
		t.Run(capture, func(t *testing.T) {
			k, service := nativeFixture(t)
			otherStore, _ := nativeFixture(t)
			profile := Profile{Service: service, Account: "owned"}
			otherAccount := Profile{Service: service, Account: "unrelated"}
			var owned []byte
			for index, fixture := range []struct {
				store   Keychain
				profile Profile
			}{{k, profile}, {k, otherAccount}, {otherStore, profile}} {
				if _, err := nativeIdentity(fixture.store.path, fixture.profile); !nativeFailureIs(err, Missing) {
					t.Fatalf("synthetic allocation was not absent: %v", err)
				}
				identity := initializeProofIdentity(t, fixture.store, fixture.profile, []byte(`{"synthetic":true}`))
				if index == 0 {
					owned = identity
				}
			}
			if len(owned) == 0 {
				t.Fatal("initialized synthetic identity was not captured")
			}
			before, err := aclUsageKeychainFixture(k.path, service, profile.Account)
			if err != nil {
				t.Fatal(err)
			}
			switch capture {
			case "later-capture-failed":
				// A failing later metadata lookup does not lose the captured reference.
				if _, err := proofIdentityFixture(filepath.Join(t.TempDir(), "missing.keychain"), profile); err == nil {
					t.Fatal("metadata lookup failure precondition did not fail")
				}
			case "different-identity":
				owned, err = proofIdentityFixture(otherStore.path, profile)
				if err != nil {
					t.Fatal(err)
				}
			}
			err = deleteProofItem(k.path, profile, owned)
			if capture == "different-identity" {
				if err == nil || !strings.Contains(err.Error(), "identity changed") {
					t.Fatalf("cleanup did not refuse a different identity: %v", err)
				}
				after, err := aclUsageKeychainFixture(k.path, service, profile.Account)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("refused cleanup changed ACL: %v", err)
				}
				if !bytes.Equal(readProofSecurityItem(t, k.path, profile), []byte(`{"synthetic":true}`)) {
					t.Fatal("refused cleanup changed synthetic payload")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := nativeIdentity(k.path, profile); !nativeFailureIs(err, Missing) {
					t.Fatalf("cleanup did not delete owned item: %v", err)
				}
			}
			for _, fixture := range []struct {
				store   Keychain
				profile Profile
			}{{k, otherAccount}, {otherStore, profile}} {
				if !bytes.Equal(readProofSecurityItem(t, fixture.store.path, fixture.profile), []byte(`{"synthetic":true}`)) {
					t.Fatal("cleanup changed an unrelated synthetic item")
				}
			}
		})
	}
}

// Temporary-store fixtures own the whole store, so its parent cleanup remains
// available even if identity capture fails. Login-store proof cleanup never
// deletes the store; it uses marker-scoped recovery after initial capture failure.
func initializeProofIdentity(t *testing.T, k Keychain, profile Profile, payload []byte) []byte {
	t.Helper()
	if err := k.InitializeNative(profile, payload); err != nil {
		t.Fatal(err)
	}
	reference, err := proofIdentityFixture(k.path, profile)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

// Bounds isolated synthetic proof children only, never production helper writes
// or a real-provider refresh. Parent owns and removes each temporary store.
func runNativeCorrectionChild(t *testing.T, test string, env []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+test+"$")
	cmd.Env = append(os.Environ(), env...)
	output, err := cmd.CombinedOutput()
	if bytes.Contains(output, []byte("-secret")) {
		t.Fatal("synthetic child exposed credential data")
	}
	if err != nil {
		t.Fatal("synthetic proof child failed; raw output suppressed")
	}
}
