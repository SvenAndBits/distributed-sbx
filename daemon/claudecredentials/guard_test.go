//go:build !claude_native_refresh_proof

package claudecredentials

import (
	"crypto/rand"
	"errors"
	"testing"
)

// guardProfile names an item no Claude login uses, so a broken guard could
// select nothing the operator owns.
func guardProfile(t *testing.T) Profile {
	t.Helper()
	return Profile{Service: "distributed-guard-fixture-" + rand.Text(), Account: "fixture"}
}

func TestClaudeDefaultKeychainRefusedInTestBinary(t *testing.T) {
	if !testing.Testing() {
		t.Fatal("precondition: testing.Testing() is false inside a test")
	}
	profile := guardProfile(t)
	// The consent variable only matters in the tagged proof build.
	t.Setenv("DISTRIBUTED_CLAUDE_PROVIDER_PROOF", "I_AUTHORIZE_EXISTING_CI_ACCOUNT_TOKEN_ROTATION_AND_TWO_MODEL_REQUESTS")
	// validateToolTarget is the seam every native metadata read and every
	// security invocation passes before reaching the Keychain.
	if err := validateToolTarget("", profile); !errors.Is(err, ErrDefaultKeychainInTest) {
		t.Fatalf("default search list in a test binary: %v, want ErrDefaultKeychainInTest", err)
	}
	// runSecurity refuses before it starts /usr/bin/security.
	if output, err := runSecurity("", profile, "find-generic-password", "-w"); !errors.Is(err, ErrDefaultKeychainInTest) || output != nil {
		t.Fatalf("security against the default search list: %v, want ErrDefaultKeychainInTest and no output", err)
	}
	// An explicit store path is still validated on its own terms.
	if err := validateToolTarget(t.TempDir()+"/missing.keychain-db", profile); errors.Is(err, ErrDefaultKeychainInTest) {
		t.Fatal("an explicit temporary Keychain path was refused as the default search list")
	}
}
