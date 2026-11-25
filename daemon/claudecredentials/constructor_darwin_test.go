//go:build darwin && cgo

package claudecredentials

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestNativeClaudeKeychainUpdateRequiresSelectedItem(t *testing.T) {
	if err := (Keychain{}).UpdateOAuth(Item{}, map[string]json.RawMessage{"accessToken": json.RawMessage(`"fixture"`)}); !nativeFailureIs(err, InvalidRequest) {
		t.Fatalf("update without selected native identity: %v", err)
	}
}

func TestNativeClaudeKeychainConstructorIsolation(t *testing.T) {
	first, service := nativeFixture(t)
	second, _ := nativeFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeClaudeKeychainConstructorChild$")
	cmd.Env = append(os.Environ(), "DISTRIBUTED_KEYCHAIN_CONSTRUCTOR_FIRST="+first.path, "DISTRIBUTED_KEYCHAIN_CONSTRUCTOR_SECOND="+second.path, "DISTRIBUTED_KEYCHAIN_CONSTRUCTOR_SERVICE="+service)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("constructor fixture exceeded deadline")
	}
	if err != nil {
		t.Fatalf("constructor fixture: %v: %s", err, output)
	}
}

func TestNativeClaudeKeychainConstructorChild(t *testing.T) {
	first := os.Getenv("DISTRIBUTED_KEYCHAIN_CONSTRUCTOR_FIRST")
	// Only the bounded parent selects isolated stores.
	if first == "" {
		return
	}
	second := os.Getenv("DISTRIBUTED_KEYCHAIN_CONSTRUCTOR_SECOND")
	profile := Profile{Service: os.Getenv("DISTRIBUTED_KEYCHAIN_CONSTRUCTOR_SERVICE"), Account: "fixture"}
	k := NewKeychain(first)
	if err := k.writeFixture(profile.Service, profile.Account, []byte(`{"fixture":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := k.ReadNative(profile); err != nil {
		t.Fatal(err)
	}
	if _, err := NewKeychain(second).ReadNative(profile); !nativeFailureIs(err, Missing) {
		t.Fatalf("explicit store searched another Keychain: %v", err)
	}
	missing := filepath.Join(filepath.Dir(second), "absent.keychain-db")
	if _, err := NewKeychain(missing).ReadNative(profile); err == nil {
		t.Fatal("missing explicit store fell back to another Keychain")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("store selector created the missing Keychain")
	}
}
