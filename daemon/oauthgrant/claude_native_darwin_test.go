//go:build darwin && cgo

package oauthgrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestNativeClaudeKeychainShippedProfileSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "custom-profile"))
	t.Setenv("CLAUDE_SECURESTORAGE_CONFIG_DIR", filepath.Join(home, "secure-profile"))
	t.Setenv("CLAUDE_CODE_CUSTOM_OAUTH_URL", "")
	t.Setenv("USER", "fixture")
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	// Selection only: nothing reads this unopened temporary store path.
	keychain := claudecredentials.NewKeychain(filepath.Join(home, "selection.keychain-db"))
	store, err := NewStore(catalog, home, keychain)
	if err != nil {
		t.Fatal(err)
	}
	want, err := claudecredentials.ResolveProfile(home, os.Environ(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if source := store.sources["anthropic"]; source.native == nil || source.native.profile != want || source.native.keychain != keychain {
		t.Fatal("shipped broker source did not select the injected Keychain with the effective native profile")
	}
	// Without an injected Keychain the shipped source stays on its host file.
	store, err = NewStore(catalog, home, nil)
	if err != nil || store.sources["anthropic"].native != nil {
		t.Fatal("a store without an injected Keychain selected native storage")
	}
	// An explicit file source is independent of macOS native selection.
	catalog.Services["anthropic"].OAuth.Source.Native = ""
	store, err = NewStore(catalog, home, keychain)
	if err != nil || store.sources["anthropic"].native != nil {
		t.Fatal("explicit custom file source selected Keychain")
	}
}

func TestNativeClaudeKeychainBroker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Library", "Keychains", "oauth.keychain-db")
	if err := grantKeychainFixture(path, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := grantKeychainFixture(path, false); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeClaudeKeychainBrokerChild$")
	cmd.Env = append(os.Environ(), "DISTRIBUTED_OAUTH_KEYCHAIN_FIXTURE="+path)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("native broker fixture exceeded deadline")
	}
	if err != nil {
		t.Fatalf("native broker fixture: %v: %s", err, output)
	}
}

func TestNativeClaudeKeychainBrokerChild(t *testing.T) {
	path := os.Getenv("DISTRIBUTED_OAUTH_KEYCHAIN_FIXTURE")
	// Only the bounded parent supplies an isolated Keychain.
	if path == "" {
		return
	}
	k := claudecredentials.NewKeychain(path)
	profile := claudecredentials.Profile{Directory: filepath.Join(t.TempDir(), "claude-profile"), Service: "distributed-oauth-fixture", Account: "fixture"}
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"stale-file-access","refreshToken":"stale-file-refresh"}}`)
	stale, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	source := store.sources["claude"]
	source.native = &nativeClaudeSource{keychain: k, profile: profile}
	type observation struct {
		key string
		err error
	}
	var observations []observation
	store.Notify = func(key, service string, err error) {
		if service != "claude" {
			t.Error("native store observation named another service")
		}
		observations = append(observations, observation{key: key, err: err})
	}
	for _, operation := range []func() error{
		func() error { _, err := store.Load(t.Context(), "claude"); return err },
		func() error { _, _, err := store.Current(t.Context(), "claude"); return err },
		func() error { _, err := store.Expiry(t.Context(), "claude"); return err },
		func() error { _, err := store.Siblings(t.Context(), "claude"); return err },
		func() error { _, err := store.Commit(t.Context(), "claude", 0, "a", "r", nil, ""); return err },
	} {
		if err := operation(); err == nil || !strings.Contains(err.Error(), "distributed-node claude-keychain authorize") {
			t.Fatal("missing native storage did not require explicit setup")
		}
	}
	if len(observations) != 5 {
		t.Fatal("native seed/store failures did not publish their operation observations")
	}
	for i, observation := range observations {
		operation := "grant-unavailable:"
		if i == 4 {
			operation = "grant-write-failed:"
		}
		if observation.err == nil || observation.key != operation+"claude/"+profile.Service+"/"+profile.Account {
			t.Fatal("native seed/store failure used the wrong operation/profile notice")
		}
	}
	if _, err := k.ReadNative(profile); !nativeFailure(err, claudecredentials.Missing) {
		t.Fatal("automatic operations created native storage")
	}
	// Explicit fixture initialization, not the broker's background path.
	if err := grantKeychainWriteFixture(path, profile, []byte(`{"unrelated":{"secret":"host-only"}}`)); err != nil {
		t.Fatal(err)
	}
	if grant, err := store.Load(t.Context(), "claude"); err != nil || grant.Generation != 0 {
		t.Fatal("initialized empty item did not allow first login")
	}
	if expiry, err := store.Expiry(t.Context(), "claude"); err != nil || expiry != 0 {
		t.Fatal("empty native item has an expiry")
	}
	if siblings, err := store.Siblings(t.Context(), "claude"); err != nil || len(siblings) != 0 {
		t.Fatal("empty native item has carried fields")
	}
	if _, present, err := store.Current(t.Context(), "claude"); err != nil || present {
		t.Fatal("empty item appeared logged in")
	}
	for _, observation := range observations[5:] {
		if observation.err != nil || strings.HasPrefix(observation.key, "grant-write-failed:") {
			t.Fatal("healthy native read cleared the separate write-failure condition")
		}
	}

	// Darwin Unix sockets have a short path limit; testing.TempDir includes the
	// full test name. Keep this owned directory's basename short instead.
	socketDir, err := os.MkdirTemp("", "oauth-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(socketDir); err != nil {
			t.Error(err)
		}
	})
	socket := filepath.Join(socketDir, "oauth.sock")
	broker, err := Listen(t.Context(), socket, store, testSentinels(t), testMinted(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	broker.Notify = func(key, service string, err error) {
		if service != "claude" || !strings.HasSuffix(key, ":claude/"+profile.Service+"/"+profile.Account) {
			t.Error("native notice is not scoped to service and effective profile")
		}
	}
	broker.beforeLeaseAcquire = func() {
		item, err := k.ReadNative(profile)
		if err != nil {
			t.Error(err)
			return
		}
		// Simulate a native host rotation immediately before the broker acquires
		// the refresh lock. The lease must reload, not return a cached grant.
		if bytes.Contains(item.Payload(), []byte(`"claudeAiOauth"`)) {
			if err := k.UpdateOAuth(item, map[string]json.RawMessage{"accessToken": json.RawMessage(`"host-before-lease"`), "refreshToken": json.RawMessage(`"host-before-lease-refresh"`)}); err != nil {
				t.Error(err)
			}
		}
	}
	served := make(chan error, 1)
	go func() { served <- broker.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := broker.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	// This loopback endpoint proves broker/storage exchange, not real-provider
	// refresh interoperability with installed Claude (a separate merge gate).
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("grant_type") != "authorization_code" && r.Form.Get("grant_type") != "refresh_token" {
			t.Error("unexpected OAuth flow")
		}
		if r.Form.Get("grant_type") == "refresh_token" && r.Form.Get("refresh_token") != "host-before-lease-refresh" {
			t.Error("loopback refresh did not receive the native grant")
		}
		for _, path := range []string{filepath.Join(profile.Directory, ".oauth_refresh.lock"), profile.Directory + ".lock"} {
			if _, err := os.Stat(path); err != nil {
				t.Error("broker did not hold native refresh locks across the token exchange")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"access_token":"fixture-access","refresh_token":"fixture-refresh","scope":"user:inference user:profile"}`)); err != nil {
			t.Error(err)
		}
	}))
	defer endpoint.Close()
	for _, flow := range []string{"authorization_code", "refresh_token"} {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close() //nolint:errcheck // fixture closes every leased connection
		if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		encoder, decoder := json.NewEncoder(conn), json.NewDecoder(conn)
		if err := encoder.Encode(Request{Action: actionAcquire, GrantID: testGrant}); err != nil {
			t.Fatal(err)
		}
		var loaded Response
		if err := decoder.Decode(&loaded); err != nil {
			t.Fatal(err)
		}
		if loaded.Error != "" {
			t.Fatal("broker native load failed")
		}
		if flow == "refresh_token" && loaded.Access != "host-before-lease" {
			t.Fatal("broker did not reload the host rotation after acquiring its native lease")
		}
		form := url.Values{"grant_type": {flow}, "refresh_token": {loaded.Refresh}}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint.URL, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := endpoint.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var tokens struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
			Scope   string `json:"scope"`
		}
		err = json.NewDecoder(response.Body).Decode(&tokens)
		closeErr := response.Body.Close()
		if err != nil || closeErr != nil || response.StatusCode != http.StatusOK {
			t.Fatal("loopback token exchange failed")
		}
		expires := uint64(123456)
		if err := encoder.Encode(Request{Action: actionCommit, GrantID: testGrant, Generation: loaded.Generation, Access: tokens.Access, Refresh: tokens.Refresh, Scope: tokens.Scope, ExpiresAt: &expires}); err != nil {
			t.Fatal(err)
		}
		var committed Response
		if err := decoder.Decode(&committed); err != nil {
			t.Fatal(err)
		}
		if committed.OK == nil || !*committed.OK || committed.Error != "" {
			t.Fatal("native broker commit failed")
		}
		if _, err := os.Stat(filepath.Join(profile.Directory, ".oauth_refresh.lock")); !os.IsNotExist(err) {
			t.Fatal("completed broker lease retained the native refresh lock")
		}
		current, present, err := store.Current(t.Context(), "claude")
		if err != nil || !present || current.Access != tokens.Access || current.Generation != committed.Generation {
			t.Fatal("committed native payload/generation not visible")
		}
		if expiry, err := store.Expiry(t.Context(), "claude"); err != nil || expiry != expires {
			t.Fatal("native expiry not visible")
		}
	}
	item, err := k.ReadNative(profile)
	if err != nil || !bytes.Contains(item.Payload(), []byte(`"host-only"`)) {
		t.Fatal("native update lost unrelated credential fields")
	}
	if err := k.UpdateOAuth(item, map[string]json.RawMessage{"private": json.RawMessage(`"host-private"`), "subscriptionType": json.RawMessage(`"fixture-access"`), "rateLimitTier": json.RawMessage(`"tier"`)}); err != nil {
		t.Fatal(err)
	}
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil || siblings["rateLimitTier"] != "tier" || siblings["private"] != nil || siblings["subscriptionType"] != nil {
		t.Fatal("native carried-field allowlist/secret suppression failed")
	}
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	item, err = k.ReadNative(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.UpdateOAuth(item, map[string]json.RawMessage{"accessToken": json.RawMessage(`"host-rotation"`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "stale", "stale", nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("intervening host rotation was overwritten")
	}
	// Force a second interleaving after the commit's own read, immediately before
	// the native update's payload comparison. This still uses the real Keychain.
	source.native.keychain = interleavedKeychain{Keychain: k}
	loaded, err = store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "stale", "stale", nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("last-check host rotation was overwritten")
	}
	item, err = k.ReadNative(profile)
	if err != nil || !bytes.Contains(item.Payload(), []byte(`"intervening-host-rotation"`)) || !bytes.Contains(item.Payload(), []byte(`"private":"host-private"`)) {
		t.Fatal("conflict lost the host rotation or unrelated grant fields")
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(after, stale) {
		t.Fatal("native broker wrote the stale credential file")
	}
	// Removing the stale file must not affect any native consumer either.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(t.Context(), "claude"); err != nil {
		t.Fatal("native broker depended on the old credential file")
	}
	source.native.keychain = k
	malformed := []byte(`{"claudeAiOauth":{"accessToken":5,"refreshToken":"fixture-refresh"}}`)
	if err := grantKeychainWriteFixture(path, profile, malformed); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(t.Context(), "claude"); !nativeFailure(err, claudecredentials.Malformed) {
		t.Fatal("malformed native grant did not fail closed")
	}
	if _, err := store.Commit(t.Context(), "claude", 0, "replacement", "replacement", nil, ""); !nativeFailure(err, claudecredentials.Malformed) {
		t.Fatal("malformed native grant accepted a first-login replacement")
	}
	item, err = k.ReadNative(profile)
	if err != nil || !bytes.Equal(item.Payload(), malformed) {
		t.Fatal("failed native operation changed malformed storage")
	}
}

type interleavedKeychain struct {
	claudecredentials.Keychain
}

func (k interleavedKeychain) UpdateOAuth(item claudecredentials.Item, changes map[string]json.RawMessage) error {
	if err := k.Keychain.UpdateOAuth(item, map[string]json.RawMessage{"accessToken": json.RawMessage(`"intervening-host-rotation"`)}); err != nil {
		return err
	}
	return k.Keychain.UpdateOAuth(item, changes)
}

func nativeFailure(err error, kind claudecredentials.Failure) bool {
	var native *claudecredentials.Error
	return errors.As(err, &native) && native.Kind == kind
}
