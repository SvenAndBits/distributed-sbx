//go:build !darwin || !cgo

package claudecredentials

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestNativeClaudeKeychainConstructorUnsupported(t *testing.T) {
	k := NewKeychain(filepath.Join(t.TempDir(), "missing.keychain-db"))
	_, err := k.ReadNative(Profile{Service: "fixture", Account: "fixture"})
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != UnsupportedBuild {
		t.Fatalf("explicit store selected a fallback: %v", err)
	}
}
