//go:build darwin && cgo && !claude_native_refresh_proof

package claudecredentials

import (
	"errors"
	"testing"
)

func TestClaudeDefaultKeychainOperationsRefusedInTestBinary(t *testing.T) {
	profile := guardProfile(t)
	for name, operation := range map[string]func() error{
		"zero value read":    func() error { _, err := (Keychain{}).ReadNative(profile); return err },
		"empty path read":    func() error { _, err := NewKeychain("").ReadNative(profile); return err },
		"initialization":     func() error { return NewKeychain("").InitializeNative(profile, []byte(`{}`)) },
		"metadata selection": func() error { _, err := nativeIdentity("", profile); return err },
	} {
		if err := operation(); !errors.Is(err, ErrDefaultKeychainInTest) {
			t.Errorf("%s: %v, want ErrDefaultKeychainInTest", name, err)
		}
	}
}
