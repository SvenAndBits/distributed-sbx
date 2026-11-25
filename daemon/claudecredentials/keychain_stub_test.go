//go:build !darwin || !cgo

package claudecredentials

import (
	"errors"
	"testing"
)

func TestNativeClaudeKeychainUnsupportedBuild(t *testing.T) {
	if Available() {
		t.Fatal("native Keychain reported available on an unsupported build")
	}
	k := Keychain{}
	var failure *Error
	if _, err := k.ReadNative(Profile{}); !errors.As(err, &failure) || failure.Kind != UnsupportedBuild {
		t.Fatalf("native read: %v", err)
	}
	if err := k.UpdateOAuth(Item{}, nil); !errors.As(err, &failure) || failure.Kind != UnsupportedBuild {
		t.Fatalf("native update: %v", err)
	}
	if err := k.InitializeNative(Profile{}, []byte(`{}`)); !errors.As(err, &failure) || failure.Kind != UnsupportedBuild {
		t.Fatalf("native create: %v", err)
	}
}
