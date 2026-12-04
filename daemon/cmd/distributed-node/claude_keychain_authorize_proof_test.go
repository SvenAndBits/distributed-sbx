//go:build darwin && cgo && claude_keychain_authorize_proof

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
)

// Run this test binary directly from a logged-in desktop terminal, not through
// go test (which closes test stdin). Only this owned modern temporary Keychain
// can be initialized. No login Keychain or search-list operation is performed.
func TestNativeClaudeKeychainForegroundAuthorization(t *testing.T) {
	if os.Getenv("DISTRIBUTED_CLAUDE_KEYCHAIN_AUTHORIZE_PROOF") != "1" {
		t.Fatal("foreground proof requires DISTRIBUTED_CLAUDE_KEYCHAIN_AUTHORIZE_PROOF=1")
	}
	if !diag.DesktopSession(t.Context()) {
		t.Fatal("authorization needs a logged-in desktop session; SSH is not supported")
	}
	profile, err := claudeProfile()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Library", "Keychains")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "authorization.keychain-db")
	t.Logf("Owned temporary Keychain: %s (removed when the proof returns)", path)
	if err := createClaudeDiagnosticFixture(path, profile, ""); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deleteClaudeDiagnosticFixture(path); err != nil {
			t.Error(err)
		}
	}()
	k := claudecredentials.NewKeychain(path)
	if got := claudeRead(k, profile); got.Outcome != "missing" {
		t.Fatalf("empty-store precondition: %+v", got)
	}
	var stdout, stderr bytes.Buffer
	out := &output{stdout: &stdout}
	root := newRootWithOutput(out, &stderr, os.Stdin)
	command, _, err := root.Find([]string{"claude-keychain"})
	if err != nil {
		t.Fatal(err)
	}
	root.RemoveCommand(command)
	root.AddCommand(newClaudeKeychainCommand(out, k))
	root.SetArgs([]string{"claude-keychain", "authorize", "--json"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("foreground initialization/authorization: %v", err)
	}
	var result diag.ClaudeAccess
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Context != "offline" || result.Outcome != "not-logged-in" || !result.ReadAccess {
		t.Fatalf("node access not verified: %+v", result)
	}
	if got := claudeRead(k, profile); !got.ReadAccess || got.Outcome != "not-logged-in" {
		t.Fatalf("shared-tool read verification: %+v", got)
	}
}
