//go:build claude_native_refresh_proof

package claudecredentials

import (
	"errors"
	"testing"
)

// Run with: go test -tags claude_native_refresh_proof ./daemon/claudecredentials -run '^TestClaudeDefaultKeychainRefusedWithoutProofConsent$'
func TestClaudeDefaultKeychainRefusedWithoutProofConsent(t *testing.T) {
	t.Setenv("DISTRIBUTED_CLAUDE_PROVIDER_PROOF", "")
	profile := Profile{Service: "distributed-guard-fixture", Account: "fixture"}
	if err := validateToolTarget("", profile); !errors.Is(err, ErrDefaultKeychainInTest) {
		t.Fatalf("default search list with the proof tag but no consent: %v, want ErrDefaultKeychainInTest", err)
	}
	t.Setenv("DISTRIBUTED_CLAUDE_PROVIDER_PROOF", "yes")
	if err := validateToolTarget("", profile); !errors.Is(err, ErrDefaultKeychainInTest) {
		t.Fatalf("default search list with a wrong consent value: %v, want ErrDefaultKeychainInTest", err)
	}
	// Only the exact consent value lifts the guard; validateToolTarget itself
	// touches no Keychain.
	t.Setenv("DISTRIBUTED_CLAUDE_PROVIDER_PROOF", ProviderProofConsent)
	if err := validateToolTarget("", profile); err != nil {
		t.Fatalf("default search list with consent: %v, want nil", err)
	}
}
