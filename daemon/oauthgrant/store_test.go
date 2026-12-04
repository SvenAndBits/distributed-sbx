package oauthgrant

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func testStore(t *testing.T, body string) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	file := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog := &sandbox.Catalog{Services: map[string]sandbox.Service{
		"claude": {OAuth: &sandbox.OAuthService{Source: &sandbox.GrantFile{
			Path: "~/.claude/.credentials.json", Object: "claudeAiOauth", Access: "accessToken", Refresh: "refreshToken", Expires: "expiresAt",
			Scopes: "scopes",
			// A copy of the shipped anthropic entry's list, so these read like
			// a real node. `TestDefaultCatalog` (`daemon/sandbox`) is what
			// holds the shipped one; nothing holds this copy to it, and
			// nothing here needs it to be the same list.
			Carry: []string{"scopes", "subscriptionType", "rateLimitTier", "refreshTokenExpiresAt"},
		}}},
	}}
	store, err := NewStore(catalog, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, file
}

// carryingStore is testStore with a `carry` list of the test's own, for the
// cases about which fields may be carried rather than about the shipped set.
func carryingStore(t *testing.T, carry []string, body string) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	file := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := &sandbox.Catalog{Services: map[string]sandbox.Service{
		"claude": {OAuth: &sandbox.OAuthService{Source: &sandbox.GrantFile{
			Path: "~/.claude/.credentials.json", Object: "claudeAiOauth",
			Access: "accessToken", Refresh: "refreshToken", Expires: "expiresAt", Carry: carry,
		}}},
	}}
	store, err := NewStore(catalog, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, file
}

func TestStoreLoadAndCommitPreservesCredentialFile(t *testing.T) {
	store, file := testStore(t, `{
  "claudeAiOauth": {"accessToken":"old-access","refreshToken":"old-refresh","expiresAt":123},
  "other": {"kept": true}
}`)
	grant, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if grant.Access != "old-access" || grant.Refresh != "old-refresh" || grant.Generation == 0 {
		t.Fatalf("unexpected grant: %+v", grant)
	}

	expiresAt := uint64(456)
	updated, err := store.Commit(t.Context(), "claude", grant.Generation, "new-access", "new-refresh", &expiresAt, "")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Generation == grant.Generation {
		t.Error("generation did not change")
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	oauth := document["claudeAiOauth"].(map[string]any)
	if oauth["accessToken"] != "new-access" || oauth["refreshToken"] != "new-refresh" {
		t.Errorf("tokens were not updated: %+v", oauth)
	}
	if oauth["expiresAt"] != float64(456) || document["other"].(map[string]any)["kept"] != true {
		t.Errorf("unrelated data was not preserved: %+v", document)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o; want 600", info.Mode().Perm())
	}
}

func TestStoreRejectsStaleGeneration(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"}}`)
	grant, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), "claude", grant.Generation, "winner-access", "winner-refresh", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), "claude", grant.Generation, "loser-access", "loser-refresh", nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("second commit error = %v; want conflict", err)
	}
	current, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if current.Access != "winner-access" || current.Refresh != "winner-refresh" {
		t.Fatalf("stale commit changed grant: %+v", current)
	}
}

func TestStoreFailuresDoNotExposeTokens(t *testing.T) {
	const access = "access-secret-value"
	const refresh = "refresh-secret-value"
	for _, tc := range []struct {
		name string
		body string
	}{
		{"malformed JSON", `{"claudeAiOauth":{"accessToken":"` + access + `"`},
		{"missing refresh", `{"claudeAiOauth":{"accessToken":"` + access + `","other":"` + refresh + `"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := testStore(t, tc.body)
			_, err := store.Load(t.Context(), "claude")
			if err == nil {
				t.Fatal("load succeeded")
			}
			if strings.Contains(err.Error(), access) || strings.Contains(err.Error(), refresh) {
				t.Fatalf("error exposed a credential value: %v", err)
			}
		})
	}
}

func TestStoreOnlyAddressesCatalogGrants(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"access","refreshToken":"refresh"}}`)
	_, err := store.Load(t.Context(), file)
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("arbitrary path error = %v", err)
	}
}

// TestStoreExpiryReadsTheHostDocumentsDate: the expiry the seeds carry is the
// host document's, in milliseconds since the epoch, and no token comes back
// with it.
func TestStoreExpiryReadsTheHostDocumentsDate(t *testing.T) {
	store, _ := testStore(t, `{
  "claudeAiOauth": {"accessToken":"old-access","refreshToken":"old-refresh","expiresAt":1774000000000}
}`)
	expiry, err := store.Expiry(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if expiry != 1774000000000 {
		t.Errorf("expiry = %d, want the host document's date", expiry)
	}
}

// TestStoreExpiryIgnoresANegativeDate: a clock that ran backwards or a
// hand-edited file must not wrap into a uint64 that reads as an expiry
// centuries away. Zero is the honest answer — a date in the past.
func TestStoreExpiryIgnoresANegativeDate(t *testing.T) {
	store, _ := testStore(t, `{
  "claudeAiOauth": {"accessToken":"a","refreshToken":"r","expiresAt":-1}
}`)
	expiry, err := store.Expiry(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if expiry != 0 {
		t.Errorf("expiry = %d, want zero rather than a wrapped negative", expiry)
	}
}

// TestStoreExpiryIsZeroWhenTheDocumentIsAbsent: a node whose operator has not
// logged in yet has no credential file, and that is a planned state rather than
// a fault — SBX-11.2's in-VM first login is what creates it. Failing here would
// foreclose that, so the answer is a zero date and no error.
func TestStoreExpiryIsZeroWhenTheDocumentIsAbsent(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r","expiresAt":1}}`)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	expiry, err := store.Expiry(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if expiry != 0 {
		t.Errorf("expiry = %d, want zero for a node with no grant yet", expiry)
	}
}

// TestStoreExpiryIsZeroWhenTheDocumentHasNone: a grant whose file keeps no
// expiry seeds a zero rather than a guess. Zero is a date in the past, so a
// harness that reads it asks the broker rather than trusting the sentinel.
func TestStoreExpiryIsZeroWhenTheDocumentHasNone(t *testing.T) {
	store, _ := testStore(t, `{
  "claudeAiOauth": {"accessToken":"old-access","refreshToken":"old-refresh"}
}`)
	expiry, err := store.Expiry(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if expiry != 0 {
		t.Errorf("expiry = %d, want zero when the document carries none", expiry)
	}
}

// TestStoreExpiryFailsOnAMalformedDocument: a file that is there and cannot be
// parsed is said out loud — the caller fails the topic's preparation and names
// the service, rather than seeding a date it invented. This is open problem
// 14's "a malformed host OAuth source passes preparation", closed.
func TestStoreExpiryFailsOnAMalformedDocument(t *testing.T) {
	store, _ := testStore(t, "{not json")
	if _, err := store.Expiry(t.Context(), "claude"); err == nil {
		t.Fatal("a malformed credential file answered an expiry")
	}
}

// Missing file-backed grants are first-login state. Unrelated credential
// objects do not change Expiry or Current's answer for the configured grant.
//
// Load answers it too, as the empty grant at generation 0: the guest that is
// about to log in has to get an answer it can carry into a commit, and
// generation 0 is what that commit creates the object with.
func TestAMissingGrantObjectReadsAsNobodyHavingLoggedInYet(t *testing.T) {
	store, _ := testStore(t, `{"somethingElse":{"accessToken":"a"}}`)

	expiry, err := store.Expiry(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Expiry: %v", err)
	}
	if expiry != 0 {
		t.Errorf("expiry = %d, want the zero a service nobody has logged in answers", expiry)
	}
	grant, present, err := store.Current(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if present || grant != (Grant{}) {
		t.Errorf("Current = %+v, %v; want the absent grant", grant, present)
	}
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded != (Grant{}) {
		t.Errorf("Load = %+v, want the empty grant at generation 0", loaded)
	}
}

// TestLoadAnswersTheEmptyGrantWhenTheDocumentIsAbsent: the wall SBX-11.2 is
// about. A node whose operator has never logged the harness in on the host has
// no document at all, and the broker answering `grant_unavailable` there is a
// dropped TLS connection and "Socket is closed" inside the guest. The empty
// grant at generation 0 is the answer a first login starts from.
func TestLoadAnswersTheEmptyGrantWhenTheDocumentIsAbsent(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	grant, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if grant != (Grant{}) {
		t.Errorf("Load = %+v, want the empty grant at generation 0", grant)
	}
}

// TestLoadStillFailsOnADocumentThatCannotBeRead: reading absence as empty goes
// exactly as far as absence. A file that is there and malformed is open problem
// 14's source and stays an error, because a guest told "nobody has logged in"
// there would create a second login beside a document the operator cannot read.
func TestLoadStillFailsOnADocumentThatCannotBeRead(t *testing.T) {
	for name, body := range map[string]string{
		"malformed JSON":                 `{"claudeAiOauth":{"accessToken":"a"`,
		"an object with no access token": `{"claudeAiOauth":{"refreshToken":"r"}}`,
		"a key holding a string":         `{"claudeAiOauth":"garbage"}`,
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := testStore(t, body)
			if _, err := store.Load(t.Context(), "claude"); err == nil {
				t.Error("Load answered a grant for a document that cannot be read")
			}
		})
	}
}

// TestCommitCreatesTheHostDocumentFromAGuestLogin: the create path. A node with
// no credential directory at all takes the login the guest just did, and the
// document it lands in is the mode the store writes every credential file at.
func TestCommitCreatesTheHostDocumentFromAGuestLogin(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}

	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	expiresAt := uint64(1774000000000)
	committed, err := store.Commit(t.Context(), "claude", loaded.Generation, "login-access", "login-refresh", &expiresAt, "user:inference user:profile")
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if committed.Generation == 0 {
		t.Error("the created document has generation 0; a later commit could create over it")
	}

	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("reading the created document: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("the created document is not complete JSON: %s", body)
	}
	object, held := document["claudeAiOauth"].(map[string]any)
	if !held {
		t.Fatalf("the created document = %s", body)
	}
	if object["accessToken"] != "login-access" || object["refreshToken"] != "login-refresh" ||
		object["expiresAt"] != float64(expiresAt) {
		t.Fatalf("the created grant object = %+v", object)
	}
	// The scopes the token endpoint granted, as the array Claude Code reads.
	// Without them the object it created reads as not logged in, and every
	// topic seeded from it would prompt for a login again.
	if got := object["scopes"]; !reflect.DeepEqual(got, []any{"user:inference", "user:profile"}) {
		t.Fatalf("the created grant object's scopes = %#v", got)
	}

	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("document mode = %o; want 600", info.Mode().Perm())
	}
	directory, err := os.Stat(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	if directory.Mode().Perm() != 0o700 {
		t.Errorf("directory mode = %o; want 700", directory.Mode().Perm())
	}
}

// Creating a file-backed grant must preserve unrelated credential objects.
func TestCommitCreatesTheObjectBesideAnotherServicesLogin(t *testing.T) {
	store, file := testStore(t, `{"somethingElse":{"accessToken":"other-access"},"unrelated":true}`)

	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "login-access", "login-refresh", nil, ""); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	if document["claudeAiOauth"].(map[string]any)["accessToken"] != "login-access" {
		t.Fatalf("the created object = %s", body)
	}
	if document["somethingElse"].(map[string]any)["accessToken"] != "other-access" || document["unrelated"] != true {
		t.Fatalf("the other service's login was not preserved: %s", body)
	}
}

// TestCommitAtGenerationZeroNeverReplacesAnExistingLogin: the never-replace
// rule, and the reason the create path needs no separate switch. Generation 0
// means "there was no object"; a document that holds one answers the hash of
// its own bytes, so a guest that arrived carrying 0 conflicts rather than
// overwriting the operator's login.
func TestCommitAtGenerationZeroNeverReplacesAnExistingLogin(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"operator-access","refreshToken":"operator-refresh"}}`)

	if _, err := store.Commit(t.Context(), "claude", 0, "guest-access", "guest-refresh", nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("commit at generation 0 over an existing login = %v; want a conflict", err)
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "guest-access") || !strings.Contains(string(body), "operator-access") {
		t.Fatalf("the operator's login was replaced: %s", body)
	}
}

// TestSiblingsAreTheLoginWithoutItsSecrets: what a seed carries into the guest
// beside the sentinels — the fields the catalog's `carry` names, and nothing
// else the object happens to hold. `sessionKey` here is the case the list
// exists for: another credential a provider wrote beside the login, which no
// rule about the mapped keys could recognise and which nobody named.
func TestSiblingsAreTheLoginWithoutItsSecrets(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{
  "accessToken":"real-access","refreshToken":"real-refresh","expiresAt":123,
  "scopes":["user:inference","user:profile"],"subscriptionType":"max",
  "rateLimitTier":"default_claude_max_20x","refreshTokenExpiresAt":456,
  "sessionKey":"a-second-credential-nobody-named","unlisted":"whatever"
}}`)
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Siblings: %v", err)
	}
	want := map[string]any{
		"scopes":                []any{"user:inference", "user:profile"},
		"subscriptionType":      "max",
		"rateLimitTier":         "default_claude_max_20x",
		"refreshTokenExpiresAt": float64(456),
	}
	if !reflect.DeepEqual(siblings, want) {
		t.Fatalf("Siblings = %+v, want %+v", siblings, want)
	}
}

// TestSiblingsCarryOnlyWhatTheCatalogNames: the allowlist is the rule, and the
// unnamed field stays on the node whether it looks like a secret or not.
func TestSiblingsCarryOnlyWhatTheCatalogNames(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":{
  "accessToken":"real-access","refreshToken":"real-refresh",
  "scopes":["user:inference"],"sessionKey":"a-second-credential-nobody-named"
}}`)
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Siblings: %v", err)
	}
	if _, held := siblings["sessionKey"]; held {
		t.Error("a field the catalog does not name was carried to the guest")
	}
	if !reflect.DeepEqual(siblings["scopes"], []any{"user:inference"}) {
		t.Errorf("scopes = %+v, want the named field to arrive", siblings["scopes"])
	}
}

// TestACarriedNameTheLoginDoesNotHoldIsNotAFailure: every list is written for
// one document's shape and read against the one an operator's own harness
// wrote, which may predate a field or be a plan the provider does not offer.
func TestACarriedNameTheLoginDoesNotHoldIsNotAFailure(t *testing.T) {
	store, _ := testStore(t,
		`{"claudeAiOauth":{"accessToken":"host-access-token-4f1c","refreshToken":"host-refresh-token-9b3e","scopes":["user:inference"]}}`)
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Siblings: %v", err)
	}
	if len(siblings) != 1 || !reflect.DeepEqual(siblings["scopes"], []any{"user:inference"}) {
		t.Fatalf("Siblings = %+v, want the one named field the login holds", siblings)
	}
}

// TestSiblingsDropAFieldThatRepeatsAToken: the catalog's mapping names the
// secrets, and a provider that wrote the same token a second time under a name
// of its own would defeat it. A sibling holding either token at any depth is
// dropped rather than carried onto the guest's disk.
func TestSiblingsDropAFieldThatRepeatsAToken(t *testing.T) {
	store, _ := carryingStore(t, []string{"subscriptionType", "rateLimitTier", "scopes"}, `{"claudeAiOauth":{
  "accessToken":"real-access","refreshToken":"real-refresh",
  "subscriptionType":"real-access","rateLimitTier":{"email":"a@example.test","token":"real-refresh"},
  "scopes":["user:inference"]
}}`)
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Siblings: %v", err)
	}
	if _, held := siblings["subscriptionType"]; held {
		t.Error("a carried field repeating the access token reached the guest")
	}
	if _, held := siblings["rateLimitTier"]; held {
		t.Error("a carried field holding the refresh token in a nested field reached the guest")
	}
	if !reflect.DeepEqual(siblings["scopes"], []any{"user:inference"}) {
		t.Errorf("scopes = %+v, want the field that holds no token", siblings["scopes"])
	}
}

// TestSiblingsDropAFieldThatEmbedsAToken: a leaf that holds the token inside a
// longer string — a cached `Bearer …` header, a URL with it in the query — is
// the same secret on the guest's disk as the bare value.
func TestSiblingsDropAFieldThatEmbedsAToken(t *testing.T) {
	store, _ := carryingStore(t, []string{"rateLimitTier", "scopes"}, `{"claudeAiOauth":{
  "accessToken":"real-access","refreshToken":"real-refresh",
  "rateLimitTier":{"headers":["Authorization: Bearer real-access"]},
  "scopes":["user:inference"]
}}`)
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Siblings: %v", err)
	}
	if _, held := siblings["rateLimitTier"]; held {
		t.Error("a carried field embedding the access token in a longer string reached the guest")
	}
	if _, held := siblings["scopes"]; !held {
		t.Error("a carried field holding no token was dropped")
	}
}

// TestAWholeFileOfJSONNullIsNobodyHavingLoggedIn: `null` as the whole document
// decodes to a nil map, which is not the same as `{"claudeAiOauth":null}` — a
// commit that wrote the new object into a nil map would panic the node rather
// than create anything. It reads as nobody having logged in and creates the
// object like any other absence, which is what the guard in read defends.
func TestAWholeFileOfJSONNullIsNobodyHavingLoggedIn(t *testing.T) {
	store, file := testStore(t, "null\n")

	if expiry, err := store.Expiry(t.Context(), "claude"); err != nil || expiry != 0 {
		t.Errorf("Expiry = %d, %v; want the zero a service nobody has logged in answers", expiry, err)
	}
	if _, present, err := store.Current(t.Context(), "claude"); err != nil || present {
		t.Errorf("Current present = %v, err = %v; want the absent grant", present, err)
	}
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded != (Grant{}) {
		t.Fatalf("Load = %+v, want the empty grant at generation 0", loaded)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "login-access", "login-refresh", nil, ""); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("the created document is not complete JSON: %s", body)
	}
	if document["claudeAiOauth"].(map[string]any)["accessToken"] != "login-access" {
		t.Fatalf("the created document = %s", body)
	}
}

// TestSiblingsAreEmptyWhenNobodyHasLoggedIn: the first login has no host
// document to copy from, and that is not a failure.
func TestSiblingsAreEmptyWhenNobodyHasLoggedIn(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Siblings: %v", err)
	}
	if len(siblings) != 0 {
		t.Errorf("Siblings = %+v, want none", siblings)
	}
}

// TestStoreFailsWhenTheGrantObjectIsThereAndUnreadable: the narrowing above
// goes exactly as far as an absent object. An object that is there and holds
// no token under the mapped key is still open problem 14's malformed source,
// and it fails the topic's preparation naming the service rather than seeding
// a guest that cannot authenticate.
func TestStoreFailsWhenTheGrantObjectIsThereAndUnreadable(t *testing.T) {
	for name, body := range map[string]string{
		"an object with no access token": `{"claudeAiOauth":{"expiresAt":123}}`,
		// The key is there and is not an object, so the document does say
		// something about this service and cannot be read. Absent is the only
		// thing that reads as "not logged in"; this is the boundary.
		"a key holding a string": `{"claudeAiOauth":"garbage"}`,
		"a key holding a list":   `{"claudeAiOauth":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := testStore(t, body)
			if _, err := store.Expiry(t.Context(), "claude"); err == nil {
				t.Error("an unreadable grant object answered an expiry")
			}
			if _, _, err := store.Current(t.Context(), "claude"); err == nil {
				t.Error("an unreadable grant object answered a current grant")
			}
		})
	}
}

// TestAJSONNullGrantObjectIsNobodyHavingLoggedIn: `null` under the service's
// key is JSON's way of writing "nothing here", so it reads as absent rather
// than as a document that cannot be parsed — the same answer the key being
// missing gives, because it says the same thing.
func TestAJSONNullGrantObjectIsNobodyHavingLoggedIn(t *testing.T) {
	store, _ := testStore(t, `{"claudeAiOauth":null}`)
	if expiry, err := store.Expiry(t.Context(), "claude"); err != nil || expiry != 0 {
		t.Errorf("Expiry = %d, %v; want the zero a service nobody has logged in answers", expiry, err)
	}
	if _, present, err := store.Current(t.Context(), "claude"); err != nil || present {
		t.Errorf("Current present = %v, err = %v; want the absent grant", present, err)
	}
}

// unmappedExpiryStore is a grant whose catalog entry maps no expiry field —
// the shape every other case here does not have, and the one the third answer
// of Expiry's contract is about.
func unmappedExpiryStore(t *testing.T, body string) *Store {
	t.Helper()

	home := t.TempDir()
	file := filepath.Join(home, ".acme", "credentials.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := &sandbox.Catalog{Services: map[string]sandbox.Service{
		"acme": {OAuth: &sandbox.OAuthService{Source: &sandbox.GrantFile{
			Path: "~/.acme/credentials.json", Object: "oauth", Access: "access", Refresh: "refresh",
		}}},
	}}
	store, err := NewStore(catalog, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// TestStoreExpiryIsZeroWhenTheCatalogMapsNoExpiry: a container that keeps no
// expiry has none to seed, and that is not a failure.
func TestStoreExpiryIsZeroWhenTheCatalogMapsNoExpiry(t *testing.T) {
	store := unmappedExpiryStore(t, `{"oauth":{"access":"a","refresh":"r","expiresAt":1774000000000}}`)
	expiry, err := store.Expiry(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if expiry != 0 {
		t.Errorf("expiry = %d, want zero when the catalog maps no expiry field", expiry)
	}
}

// TestStoreExpiryChecksTheSourceEvenWithNoExpiryMapping: the document is read
// for every OAuth grant, so a source that is there and cannot be parsed fails
// preparation whether or not the catalog wanted a date out of it. Without this
// the check would hold for `anthropic` and quietly not for a service beside it.
func TestStoreExpiryChecksTheSourceEvenWithNoExpiryMapping(t *testing.T) {
	// The precondition: the same store answers cleanly on a well-formed file,
	// so the failure below is the malformed document and not the mapping.
	if _, err := unmappedExpiryStore(t, `{"oauth":{"access":"a","refresh":"r"}}`).Expiry(t.Context(), "acme"); err != nil {
		t.Fatalf("precondition: a readable source with no expiry mapping must succeed: %v", err)
	}
	if _, err := unmappedExpiryStore(t, "{not json").Expiry(t.Context(), "acme"); err == nil {
		t.Fatal("a malformed source passed because its catalog entry maps no expiry")
	}
}

// TestCommitWithoutAScopeCreatesTheDocumentWithoutTheField: a token endpoint
// that answers no `scope` says nothing about the grant's scopes, and the
// commit writes nothing rather than an empty array — which Claude Code would
// read as a login granted nothing.
func TestCommitWithoutAScopeCreatesTheDocumentWithoutTheField(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "login-access", "login-refresh", nil, ""); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	object := grantObject(t, file)
	if _, held := object["scopes"]; held {
		t.Fatalf("a commit carrying no scope wrote scopes anyway: %+v", object)
	}
}

// TestCommitCreatesTheDocumentWithASingleScope: the split is on the scope
// string's spaces, so one scope is one entry and not one character each.
func TestCommitCreatesTheDocumentWithASingleScope(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "a", "r", nil, "user:inference"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	object := grantObject(t, file)
	if got := object["scopes"]; !reflect.DeepEqual(got, []any{"user:inference"}) {
		t.Fatalf("scopes = %#v", got)
	}
}

// TestARefreshLeavesTheDocumentsScopesAlone: the update path's rule. A refresh
// response carries `scope` only when the granted scope differs from the one
// asked for, so a commit's scope is not evidence about what the document
// already records — and the field the operator's own harness wrote is the one
// that stays. Writing the commit's over it would let a narrower refresh
// silently shrink the login.
func TestARefreshLeavesTheDocumentsScopesAlone(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{
  "accessToken":"a","refreshToken":"r","scopes":["user:inference","user:profile"]
}}`)
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "rotated-access", "rotated-refresh", nil, "user:inference"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	object := grantObject(t, file)
	if got := object["scopes"]; !reflect.DeepEqual(got, []any{"user:inference", "user:profile"}) {
		t.Fatalf("a refresh rewrote the document's scopes: %#v", got)
	}
	if object["accessToken"] != "rotated-access" {
		t.Fatalf("the refresh did not land: %+v", object)
	}
}

// TestARefreshFillsInScopesTheDocumentNeverHad: the other half of that rule. A
// document written before this change, or by a login whose response carried no
// scope, has none — and Claude Code refuses it. The first refresh that carries
// a scope is the node's only chance to record one, so it takes it.
func TestARefreshFillsInScopesTheDocumentNeverHad(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "rotated-access", "rotated-refresh", nil, "user:inference user:profile"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	object := grantObject(t, file)
	if got := object["scopes"]; !reflect.DeepEqual(got, []any{"user:inference", "user:profile"}) {
		t.Fatalf("scopes = %#v", got)
	}
}

// grantObject is the credential file's grant object, decoded.
func grantObject(t *testing.T, file string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("reading the credential file: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("the credential file is not complete JSON: %s", body)
	}
	object, held := document["claudeAiOauth"].(map[string]any)
	if !held {
		t.Fatalf("the credential file holds no grant object: %s", body)
	}
	return object
}

// TestAScopeCreatedByAGuestLoginIsCarriedToTheNextTopic: the create path and
// the `carry` allowlist are one chain, and this is the joint. The scopes the
// commit recorded are exactly what a later topic's seed reads out of the host
// document — the tagged TestALoginCreatedInsideASandboxSeedsItsScopes
// (daemon/sandbox/vm) follows them the rest of the way into the guest's file.
func TestAScopeCreatedByAGuestLoginIsCarriedToTheNextTopic(t *testing.T) {
	store, file := testStore(t, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`)
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := store.Commit(t.Context(), "claude", loaded.Generation, "login-access", "login-refresh",
		nil, "user:inference user:profile"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	siblings, err := store.Siblings(t.Context(), "claude")
	if err != nil {
		t.Fatalf("Siblings: %v", err)
	}
	if got := siblings["scopes"]; !reflect.DeepEqual(got, []any{"user:inference", "user:profile"}) {
		t.Fatalf("carried scopes = %#v; a topic seeded without them prompts for a login again", got)
	}
}
