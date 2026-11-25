//go:build darwin && cgo

package claudecredentials

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Native fixtures never select the runner's login Keychain or existing items.
func nativeFixture(t *testing.T) (Keychain, string) {
	t.Helper()
	service := fmt.Sprintf("com.github.svenandbits.distributed-sbx.test.native.%x", randomUsageFixtureID(t))
	directory := filepath.Join(t.TempDir(), "Library", "Keychains")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "native.keychain-db")
	if err := createUsageKeychainFixture(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := deleteUsageKeychainFixture(path); err != nil {
			t.Error(err)
		}
	})
	return NewKeychain(path), service
}

func randomUsageFixtureID(t *testing.T) []byte {
	t.Helper()
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	return id
}
