package oauthgrant

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func nativeDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "native.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `CREATE TABLE credential (id text PRIMARY KEY, integration_id text, label text NOT NULL, value text NOT NULL, connector_id text, method_id text, active integer, time_created integer NOT NULL, time_updated integer NOT NULL)`)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

func nativeLogin(t *testing.T, path, access string, active bool) opencodecredentials.Credential {
	t.Helper()
	store, err := opencodecredentials.Open(t.Context(), path, opencodecredentials.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"type": "oauth", "methodID": "claude-max", "access": access, "refresh": "refresh-" + access, "expires": int64(100), "metadata": map[string]any{"scopes": []string{"user:inference"}, "secretCopy": access}})
	if err != nil {
		t.Fatal(err)
	}
	value, err := opencodecredentials.ParseValue(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Create(t.Context(), opencodecredentials.CreateInput{IntegrationID: "anthropic", Value: value, Activate: active})
	if err := errors.Join(err, store.Close()); err != nil {
		t.Fatal(err)
	}
	return c
}

func boundNativeStore(t *testing.T, path string) (*Store, OpenCodeBinding, string) {
	t.Helper()
	store, err := NewStore(&sandbox.Catalog{Services: map[string]sandbox.Service{}}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := SelectOpenCode(t.Context(), path, "anthropic", "claude-max")
	if err != nil {
		t.Fatal(err)
	}
	id := sandbox.GrantID("tpc_native", "opencode-anthropic")
	if err := store.BindOpenCode(id, binding, sandbox.TokenShapeOpaque, []string{"scopes", "secretCopy"}); err != nil {
		t.Fatal(err)
	}
	return store, binding, id
}

func TestOpenCodeBindingSurvivesSelectionAndRefusesStaleRefresh(t *testing.T) {
	path := nativeDatabase(t)
	first := nativeLogin(t, path, "first-access", true)
	store, binding, id := boundNativeStore(t, path)
	if binding.CredentialID != first.ID {
		t.Fatal("did not bind the active account")
	}
	second := nativeLogin(t, path, "second-access", true)
	loaded, err := store.Load(t.Context(), id)
	if err != nil || loaded.Access != "first-access" {
		t.Fatalf("bound load changed account: %v", err)
	}
	fields, err := store.Siblings(t.Context(), id)
	if err != nil || len(fields) != 1 || fields["scopes"] == nil {
		t.Fatalf("metadata allowlist: %v %v", fields, err)
	}
	native, err := opencodecredentials.Open(t.Context(), path, opencodecredentials.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := native.Close(); err != nil {
			t.Error(err)
		}
	})
	before, err := native.Bound(t.Context(), first.ID, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	value, err := before.Value.WithTokens("native-rotated", "native-refresh", 200)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.CompareAndSwapValue(t.Context(), before, value); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), id, loaded.Generation, "consumed-result", "consumed-refresh", nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale refresh = %v", err)
	}
	loaded, err = store.Load(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), id, loaded.Generation, "replacement", "replacement-refresh", nil, ""); err != nil {
		t.Fatal(err)
	}
	active, err := native.Active(t.Context(), "anthropic")
	if err != nil || active.ID != second.ID {
		t.Fatalf("sandbox changed host selection: %v", err)
	}
	bound, err := native.Bound(t.Context(), first.ID, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	oauth, err := bound.Value.OAuth()
	if err != nil || oauth.Access != "replacement" || oauth.Expires != 200 {
		t.Fatalf("replacement failed: %v", err)
	}
}

func TestOpenCodeGrantOperationsHonorCancellation(t *testing.T) {
	path := nativeDatabase(t)
	nativeLogin(t, path, "private-access", true)
	store, binding, id := boundNativeStore(t, path)
	loaded, err := store.Load(t.Context(), id)
	if err != nil || loaded.Generation == 0 {
		t.Fatalf("load before cancellation: %v", err)
	}
	sentinels := testSentinels(t)
	oauth := sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "anthropic", Method: "claude-max"}}
	operations := map[string]func(context.Context) error{
		"load":     func(ctx context.Context) error { _, err := store.Load(ctx, id); return err },
		"current":  func(ctx context.Context) error { _, _, err := store.Current(ctx, id); return err },
		"expiry":   func(ctx context.Context) error { _, err := store.Expiry(ctx, id); return err },
		"siblings": func(ctx context.Context) error { _, err := store.Siblings(ctx, id); return err },
		"commit": func(ctx context.Context) error {
			_, err := store.Commit(ctx, id, loaded.Generation, "replacement", "replacement-refresh", nil, "")
			return err
		},
		"compose": func(ctx context.Context) error {
			_, err := ComposeOpenCode(ctx, "tpc_native", "opencode-anthropic", oauth, binding, store, sentinels, "/broker.sock")
			return err
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := operation(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled operation: %v", err)
			}
			if strings.Contains(err.Error(), "private-access") || strings.Contains(err.Error(), "replacement-refresh") {
				t.Fatal("cancellation error exposed credentials")
			}
		})
	}
	after, err := store.Load(t.Context(), id)
	if err != nil || after != loaded {
		t.Fatalf("canceled operations changed the grant: %v", err)
	}
}

func TestOpenCodeFirstLoginCreatesOneReservedRowAndPersistsCustody(t *testing.T) {
	path := nativeDatabase(t)
	store, binding, id := boundNativeStore(t, path)
	var persisted OpenCodeBinding
	source, err := store.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	source.sqlite.persist = func(gotID string, b OpenCodeBinding) error {
		if gotID != id {
			t.Fatal("wrong custody identity")
		}
		persisted = b
		return nil
	}
	loaded, err := store.Load(t.Context(), id)
	if err != nil || loaded.Generation != 0 {
		t.Fatalf("first login load: %v", err)
	}
	expires := uint64(300)
	updated, err := store.Commit(t.Context(), id, 0, "new-access", "new-refresh", &expires, "user:inference user:profile")
	if err != nil || updated.Generation == 0 {
		t.Fatalf("first login commit: %v", err)
	}
	if persisted.CredentialID != binding.CredentialID || persisted.TimeCreated == 0 {
		t.Fatal("first login custody not persisted")
	}
	if _, err := store.Commit(t.Context(), id, 0, "replay", "replay-refresh", nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("replayed create: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), "DELETE FROM credential WHERE id = ?", binding.CredentialID)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(t.Context(), id); !errors.Is(err, opencodecredentials.ErrNotFound) {
		t.Fatalf("deleted binding = %v", err)
	}
	// Recovery uses custody, not the now-active host account.
	nativeLogin(t, path, "other", true)
	recovered, err := NewStore(&sandbox.Catalog{Services: map[string]sandbox.Service{}}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := recovered.BindOpenCode(id, persisted, sandbox.TokenShapeOpaque, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := recovered.Load(t.Context(), id); !errors.Is(err, opencodecredentials.ErrNotFound) {
		t.Fatalf("recovery reselected account: %v", err)
	}
}

func TestOpenCodeBrokerUsesTopicCredentialIdentity(t *testing.T) {
	path := nativeDatabase(t)
	nativeLogin(t, path, "topic-one", true)
	store, _, id := boundNativeStore(t, path)
	nativeLogin(t, path, "topic-two", true)
	secondBinding, err := SelectOpenCode(t.Context(), path, "anthropic", "claude-max")
	if err != nil {
		t.Fatal(err)
	}
	secondID := sandbox.GrantID("tpc_second", "opencode-anthropic")
	if err := store.BindOpenCode(secondID, secondBinding, sandbox.TokenShapeOpaque, nil); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "broker.sock")
	broker, err := Listen(t.Context(), socket, store, testSentinels(t), testMinted(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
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
	first := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: id})
	second := brokerRequest(t, socket, Request{Action: actionLoad, GrantID: secondID})
	if first.Access != "topic-one" || second.Access != "topic-two" || first.AccessSentinel == second.AccessSentinel {
		t.Fatal("broker crossed topic credentials")
	}
}

func TestOpenCodeCompositionCarriesOnlySentinelsAndSafeMetadata(t *testing.T) {
	path := nativeDatabase(t)
	nativeLogin(t, path, "real-host-access", true)
	store, binding, _ := boundNativeStore(t, path)
	oauth := sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "anthropic", Method: "claude-max", Carry: []string{"scopes", "secretCopy"}}}
	grant, err := ComposeOpenCode(t.Context(), "tpc_composed", "opencode-anthropic", oauth, binding, store, testSentinels(t), "/broker.sock")
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "real-host-access") || strings.Contains(string(body), "refresh-real-host-access") || grant.HostFields["scopes"] == nil || grant.CredentialID != binding.CredentialID {
		t.Fatal("composition leaked a token or lost safe native identity")
	}
}

func TestOpenCodeBindingRefusesAReplacedDatabase(t *testing.T) {
	path := nativeDatabase(t)
	nativeLogin(t, path, "first", true)
	store, _, id := boundNativeStore(t, path)
	replacement := nativeDatabase(t)
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(t.Context(), id); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("replaced database: %v", err)
	}
}

func TestOpenCodeFirstLoginCustodyFailureDoesNotReplayCreation(t *testing.T) {
	path := nativeDatabase(t)
	store, binding, id := boundNativeStore(t, path)
	source, err := store.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	writes := 0
	source.sqlite.persist = func(string, OpenCodeBinding) error {
		writes++
		if writes == 1 {
			return errors.New("custody storage unavailable")
		}
		return nil
	}
	if _, err := store.Load(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), id, 0, "login-result", "login-refresh", nil, ""); err == nil {
		t.Fatal("custody failure was hidden")
	}
	// Retrying registration retries metadata only. The consumed login response
	// cannot create another row or overwrite the successfully committed tokens.
	if err := store.BindOpenCode(id, binding, sandbox.TokenShapeOpaque, nil); err != nil {
		t.Fatal(err)
	}
	if writes != 2 {
		t.Fatalf("custody writes = %d; want failed write and recovery", writes)
	}
	if _, err := store.Commit(t.Context(), id, 0, "replayed-result", "replayed-refresh", nil, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("consumed login replay: %v", err)
	}
	loaded, err := store.Load(t.Context(), id)
	if err != nil || loaded.Access != "login-result" {
		t.Fatalf("committed login changed: %v", err)
	}
}

func TestOpenCodeTopicsBoundToSameAccountShareBrokerLease(t *testing.T) {
	path := nativeDatabase(t)
	nativeLogin(t, path, "shared-account", true)
	store, binding, firstID := boundNativeStore(t, path)
	secondID := sandbox.GrantID("tpc_second", "opencode-anthropic")
	if err := store.BindOpenCode(secondID, binding, sandbox.TokenShapeOpaque, nil); err != nil {
		t.Fatal(err)
	}
	first, err := store.lookup(firstID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.lookup(secondID)
	if err != nil {
		t.Fatal(err)
	}
	if first.mu != second.mu {
		t.Fatal("two topics can acquire concurrent broker refresh leases for one native account")
	}
}

func TestOpenCodeReplacementLoginUpdatesNativeAccountMetadata(t *testing.T) {
	path := nativeDatabase(t)
	native, err := opencodecredentials.Open(t.Context(), path, opencodecredentials.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := native.Close(); err != nil {
			t.Error(err)
		}
	})
	value, err := opencodecredentials.ParseValue(`{"type":"oauth","methodID":"chatgpt-headless","access":"old-access","refresh":"old-refresh","expires":100,"metadata":{"accountID":"old-account","operatorFact":{"keep":true}}}`)
	if err != nil {
		t.Fatal(err)
	}
	before, err := native.Create(t.Context(), opencodecredentials.CreateInput{IntegrationID: "openai", Value: value, Activate: true})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := SelectOpenCode(t.Context(), path, "openai", "chatgpt-headless")
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(&sandbox.Catalog{Services: map[string]sandbox.Service{}}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	id := sandbox.GrantID("tpc_replace", "openai")
	if err := store.BindOpenCode(id, binding, sandbox.TokenShapeJWT, []string{"accountID"}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	access := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"new-account"}}`)) + ".fixture-signature"
	if _, err := store.Commit(t.Context(), id, loaded.Generation, access, "new-refresh", nil, ""); err != nil {
		t.Fatal(err)
	}
	after, err := native.Bound(t.Context(), before.ID, "openai")
	if err != nil {
		t.Fatal(err)
	}
	oauth, err := after.Value.OAuth()
	if err != nil {
		t.Fatal(err)
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(oauth.Metadata, &metadata); err != nil {
		t.Fatal(err)
	}
	if string(metadata["accountID"]) != `"new-account"` || string(metadata["operatorFact"]) != `{"keep":true}` || before.ID != after.ID || before.Label != after.Label || before.Active != after.Active {
		t.Fatalf("replacement account metadata or identity changed incorrectly: %s", oauth.Metadata)
	}
	loaded, err = store.Load(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), id, loaded.Generation, "opaque-no-account-claim", "replacement-refresh", nil, ""); err != nil {
		t.Fatal(err)
	}
	fields, err := store.Siblings(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, stale := fields["accountID"]; stale {
		t.Fatal("replacement without a claim retained the previous account header")
	}
}

func TestOpenCodeNativeAccountIDMatchesClaimPrecedence(t *testing.T) {
	for _, tc := range []struct{ claims, want string }{
		{`{"chatgpt_account_id":"top","https://api.openai.com/auth":{"chatgpt_account_id":"nested"},"organizations":[{"id":"org"}]}`, "top"},
		{`{"https://api.openai.com/auth":{"chatgpt_account_id":"nested"},"organizations":[{"id":"org"}]}`, "nested"},
		{`{"organizations":[{"id":"org"}]}`, "org"},
		{`{"chatgpt_account_id":123}`, ""},
	} {
		access := "header." + base64.RawURLEncoding.EncodeToString([]byte(tc.claims)) + ".signature"
		if got := nativeAccountID(access); got != tc.want {
			t.Fatalf("account metadata = %q; want %q", got, tc.want)
		}
	}
}
