//go:build linux

package oauthgrant

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestStoreNativeClaudeMarkerRetainsLinuxFileAuthority(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Services["anthropic"].OAuth.Source.Native != "claude-code" {
		t.Fatal("shipped native marker missing")
	}
	home := t.TempDir()
	file := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"claudeAiOauth":{"accessToken":"linux-access","refreshToken":"linux-refresh","expiresAt":123,"scopes":["user:inference"]},"unrelated":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The daemon passes the real Keychain on every platform; Linux still keeps the file.
	store, err := NewStore(catalog, home, claudecredentials.Keychain{})
	if err != nil {
		t.Fatal(err)
	}
	if store.sources["anthropic"].native != nil {
		t.Fatal("Linux selected native Keychain")
	}
	grant, err := store.Load(t.Context(), "anthropic")
	if err != nil || grant.Access != "linux-access" {
		t.Fatal("Linux file load failed")
	}
	if _, present, err := store.Current(t.Context(), "anthropic"); err != nil || !present {
		t.Fatal("Linux current failed")
	}
	if expiry, err := store.Expiry(t.Context(), "anthropic"); err != nil || expiry != 123 {
		t.Fatal("Linux expiry failed")
	}
	if siblings, err := store.Siblings(t.Context(), "anthropic"); err != nil || siblings["scopes"] == nil {
		t.Fatal("Linux siblings failed")
	}
	updated, err := store.Commit(t.Context(), "anthropic", grant.Generation, "linux-rotated", "linux-refresh-rotated", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(t.Context(), "anthropic")
	if err != nil || loaded != updated {
		t.Fatal("Linux file commit not visible")
	}
}
