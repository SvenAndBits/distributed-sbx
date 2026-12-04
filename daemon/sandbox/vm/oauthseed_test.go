package vm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// TestALoginCreatedInsideASandboxSeedsItsScopes is the whole point of the
// commit carrying a scope, end to end on the node: a first login done inside
// one topic's guest creates the host document, and the next topic is seeded
// from it.
//
// Claude Code refuses a credential object that holds only the two tokens and
// an expiry — it reads as not logged in — so a created document without its
// scopes would have every later topic prompting for a login the operator
// already did. The chain is the product's own: the store creates the document
// from the commit, `source.carry` names `scopes` as a field that may leave the
// node, Compose reads it, and mergeOAuthSeed writes it into the guest's file
// beside the sentinels.
func TestALoginCreatedInsideASandboxSeedsItsScopes(t *testing.T) {
	home := t.TempDir()
	document := filepath.Join(home, ".claude", ".credentials.json")
	service := sandbox.OAuthService{
		Source: &sandbox.GrantFile{
			Path: "~/.claude/.credentials.json", Object: "claudeAiOauth",
			Access: "accessToken", Refresh: "refreshToken", Expires: "expiresAt",
			Scopes: "scopes",
			Carry:  []string{"scopes", "subscriptionType"},
		},
	}
	catalog := &sandbox.Catalog{Services: map[string]sandbox.Service{"claude": {OAuth: &service}}}
	store, err := oauthgrant.NewStore(catalog, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	sentinels, err := oauthgrant.NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// The login inside the first topic's guest: the node has no document at
	// all, so the runtime is handed the empty grant and commits over it.
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded != (oauthgrant.Grant{}) {
		t.Fatalf("Load = %+v, want the empty grant a node nobody has logged in answers", loaded)
	}
	expiresAt := uint64(1774000000000)
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "login-access", "login-refresh",
		&expiresAt, "user:inference user:profile"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, err := os.Stat(document); err != nil {
		t.Fatalf("the login created no host document: %v", err)
	}

	// The next topic, composed off that document.
	grant, err := oauthgrant.Compose(t.Context(), "tpc_next", "claude", service, store, sentinels, "/run/oauth.sock")
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	guest := map[string]any{}
	mergeOAuthSeed(guest, sandbox.Seed{
		Object: "claudeAiOauth", Access: "accessToken", Refresh: "refreshToken", Expires: "expiresAt",
	}, grant.HostFields, grant.AccessSentinel, grant.RefreshSentinel, grant.ExpiresAt)

	object, held := guest["claudeAiOauth"].(map[string]any)
	if !held {
		t.Fatalf("seeded document = %+v", guest)
	}
	if got := object["scopes"]; !reflect.DeepEqual(got, []any{"user:inference", "user:profile"}) {
		t.Fatalf("seeded scopes = %#v; the next topic signs in with these or not at all", got)
	}
	if object["accessToken"] != grant.AccessSentinel || object["refreshToken"] != grant.RefreshSentinel {
		t.Fatalf("seeded object = %+v, want the sentinels", object)
	}
	body, err := json.Marshal(guest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "login-access") || strings.Contains(string(body), "login-refresh") {
		t.Fatalf("the seed carries the host's real tokens: %s", body)
	}
}

func TestMergeOAuthSeedPreservesUnrelatedJSONAndContainsNoTokens(t *testing.T) {
	const realAccess = "real-access-token"
	const realRefresh = "real-refresh-token"
	document := map[string]any{
		"claudeAiOauth": map[string]any{"expiresAt": float64(123), "accessToken": realAccess, "refreshToken": realRefresh},
		"unrelated":     map[string]any{"kept": true},
	}
	mergeOAuthSeed(document, sandbox.Seed{
		Object: "claudeAiOauth", Access: "accessToken", Refresh: "refreshToken",
	}, nil, "access-sentinel", "refresh-sentinel", 0)
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), realAccess) || strings.Contains(string(body), realRefresh) {
		t.Fatalf("seed contains real tokens: %s", body)
	}
	oauth := document["claudeAiOauth"].(map[string]any)
	if oauth["accessToken"] != "access-sentinel" || oauth["refreshToken"] != "refresh-sentinel" || oauth["expiresAt"] != float64(123) {
		t.Fatalf("OAuth object = %+v", oauth)
	}
	if document["unrelated"].(map[string]any)["kept"] != true {
		t.Fatalf("unrelated JSON changed: %+v", document)
	}
}

// TestMergeOAuthSeedWritesTheExpiryAndTheConstants: a container that keeps an
// expiry gets the host's, as a millisecond epoch integer, and the constants the
// catalog names are written verbatim beside it — opencode's `type: oauth` is
// what makes the file it reads back parse at all.
func TestMergeOAuthSeedWritesTheExpiryAndTheConstants(t *testing.T) {
	const expiresAt = uint64(1774000000000)
	document := map[string]any{}
	mergeOAuthSeed(document, sandbox.Seed{
		Object: "anthropic", Access: "access", Refresh: "refresh", Expires: "expires",
		Fields: map[string]string{"type": "oauth"},
	}, nil, "access-sentinel", "refresh-sentinel", expiresAt)

	object, ok := document["anthropic"].(map[string]any)
	if !ok {
		t.Fatalf("seed document = %+v, want the object the seed names", document)
	}
	if object["type"] != "oauth" {
		t.Errorf("type = %v, want the catalog's constant", object["type"])
	}
	if object["access"] != "access-sentinel" || object["refresh"] != "refresh-sentinel" {
		t.Errorf("tokens = %v %v, want the sentinels", object["access"], object["refresh"])
	}
	if object["expires"] != expiresAt {
		t.Errorf("expires = %v (%T), want the host's %d as an integer", object["expires"], object["expires"], expiresAt)
	}
	// The guest reads JSON, so what matters is what the encoder writes: an
	// integer, not 1.774e+12, which every harness's parser would refuse.
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"expires":1774000000000`) {
		t.Errorf("encoded seed = %s, want the expiry as a millisecond epoch integer", body)
	}
}

// TestMergeOAuthSeedSeedsAnExpiryOfZeroRatherThanLeavingAStaleOne: the seed
// names an expiry field, so the field is written whatever the host says. Left
// alone, a container would keep the previous login's date and treat a fresh
// sentinel as already good — or already dead — for reasons nothing here chose.
func TestMergeOAuthSeedSeedsAnExpiryOfZeroRatherThanLeavingAStaleOne(t *testing.T) {
	document := map[string]any{
		"claudeAiOauth": map[string]any{"expiresAt": float64(123)},
	}
	mergeOAuthSeed(document, sandbox.Seed{
		Object: "claudeAiOauth", Access: "accessToken", Refresh: "refreshToken", Expires: "expiresAt",
	}, nil, "access-sentinel", "refresh-sentinel", 0)

	if got := document["claudeAiOauth"].(map[string]any)["expiresAt"]; got != uint64(0) {
		t.Errorf("expiresAt = %v (%T), want the host's zero to replace the stale 123", got, got)
	}
}

// TestMergeOAuthSeedCarriesTheLoginWithoutItsSecrets: the guest sees the login
// Claude Code itself wrote, minus the secrets — the carried fields ride into
// the seeded object verbatim, because a harness given two sentinels and a date
// is reading a login missing everything it decides with, while the mapped token
// keys stay sentinels and the catalog's constants and the expiry outrank
// anything the host document happened to hold under the same name.
//
// This one is about that precedence. Which fields may be here at all is the
// catalog's `source.carry`, and keeping a secret out of them is
// oauthgrant.Store.Siblings — `TestSiblingsCarryOnlyWhatTheCatalogNames` and
// `TestSiblingsDropAFieldThatRepeatsAToken` (`daemon/oauthgrant`) are that
// half.
func TestMergeOAuthSeedCarriesTheLoginWithoutItsSecrets(t *testing.T) {
	// The shipped anthropic entry's carried fields, plus two names Siblings
	// could never hand over — `carry` may not name a mapped key — because the
	// precedence they pin is mergeOAuthSeed's own and is worth pinning
	// whatever a catalog is allowed to ask for.
	hostFields := map[string]any{
		"scopes":                []any{"user:inference", "user:profile"},
		"subscriptionType":      "max",
		"rateLimitTier":         "default_claude_max_20x",
		"refreshTokenExpiresAt": float64(1780000000000),
		// A host field spelled like the seed's own constant and like its
		// expiry, to pin the precedence rather than assume it.
		"type":    "stale",
		"expires": float64(1),
	}
	document := map[string]any{}
	mergeOAuthSeed(document, sandbox.Seed{
		Object: "anthropic", Access: "access", Refresh: "refresh", Expires: "expires",
		Fields: map[string]string{"type": "oauth"},
	}, hostFields, "access-sentinel", "refresh-sentinel", uint64(1774000000000))

	object, ok := document["anthropic"].(map[string]any)
	if !ok {
		t.Fatalf("seed document = %+v, want the object the seed names", document)
	}
	if object["subscriptionType"] != "max" || object["rateLimitTier"] != "default_claude_max_20x" ||
		object["refreshTokenExpiresAt"] != float64(1780000000000) {
		t.Errorf("host fields did not reach the guest: %+v", object)
	}
	if !reflect.DeepEqual(object["scopes"], []any{"user:inference", "user:profile"}) {
		t.Errorf("scopes = %+v, want the host document's", object["scopes"])
	}
	if object["type"] != "oauth" {
		t.Errorf("type = %v, want the catalog's constant to outrank the host field", object["type"])
	}
	if object["expires"] != uint64(1774000000000) {
		t.Errorf("expires = %v, want the grant's expiry to outrank the host field", object["expires"])
	}
	if object["access"] != "access-sentinel" || object["refresh"] != "refresh-sentinel" {
		t.Errorf("tokens = %v %v, want the sentinels", object["access"], object["refresh"])
	}
}
