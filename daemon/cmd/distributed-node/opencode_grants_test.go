package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodeserver/locatetest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodetest"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type grantStartupFixture struct {
	state, home, database string
	env                   []string
	catalog               *sandbox.Catalog
}

func newGrantStartupFixture(t *testing.T) grantStartupFixture {
	t.Helper()
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	database := filepath.Join(home, "data", "native.db")
	// OpenCode creates its own store; the node never does.
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	opencodetest.Store(t, database)
	return grantStartupFixture{state: t.TempDir(), home: home, database: database, catalog: catalog, env: []string{"HOME=" + home, "PATH=" + openCodeReporting(t, home, database)}}
}

// openCodeReporting is a PATH entry holding an opencode that reports database
// as its store.
func openCodeReporting(t *testing.T, home, database string) string {
	t.Helper()
	located := locatetest.InHome(home)
	located.Database = database
	return locatetest.Install(t, located)
}

func (f grantStartupFixture) start(t *testing.T) *oauthgrant.Store {
	t.Helper()
	store, err := newOpenCodeGrantStore(t.Context(), f.state, f.home, f.catalog, f.env, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func (f grantStartupFixture) prepare(t *testing.T, store *oauthgrant.Store, resource string) sandbox.OAuthGrant {
	t.Helper()
	sentinels, err := oauthgrant.NewSentinelStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	grant, brokered, err := store.PrepareOpenCode(t.Context(), resource, "opencode-anthropic", *f.catalog.Services["opencode-anthropic"].OAuth, sentinels, filepath.Join(f.state, "broker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if !brokered {
		t.Fatal("an installed OpenCode did not broker the grant")
	}
	return grant
}

func fixtureCustody(t *testing.T, state string) openCodeCustodyDocument {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(state, openCodeCustodyFile))
	if err != nil {
		t.Fatal(err)
	}
	var document openCodeCustodyDocument
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	if document.Version != openCodeCustodyVersion {
		t.Fatal("custody was not versioned")
	}
	for _, secret := range []string{"host-private-access", "host-private-refresh"} {
		if strings.Contains(string(body), secret) {
			t.Fatal("custody contains a host token")
		}
	}
	info, err := os.Stat(filepath.Join(state, openCodeCustodyFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("custody is not private")
	}
	return document
}

func TestOpenCodeGrantsWireFirstLoginAndBrokerRestart(t *testing.T) {
	f := newGrantStartupFixture(t)
	store := f.start(t)
	grant := f.prepare(t, store, "tpc_startup-g1")
	reserved := fixtureCustody(t, f.state).Entries[grant.ID].Binding
	if !reserved.Reserved || reserved.CredentialID != grant.CredentialID {
		t.Fatal("preparation did not persist its first-login reservation")
	}
	sentinels, err := oauthgrant.NewSentinelStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	minted, err := oauthgrant.NewMintStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	// Short Unix socket directory avoids platform socket-path length limits.
	dir, err := os.MkdirTemp("", "grant-wire-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	socket := filepath.Join(dir, "broker.sock")
	runBroker := func(store *oauthgrant.Store) (*oauthgrant.Broker, chan error) {
		broker, err := oauthgrant.Listen(t.Context(), socket, store, sentinels, minted)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- broker.Serve(t.Context()) }()
		return broker, done
	}
	broker, done := runBroker(store)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	encoder, decoder := json.NewEncoder(conn), json.NewDecoder(conn)
	if err := encoder.Encode(oauthgrant.Request{Action: "acquire", GrantID: grant.ID}); err != nil {
		t.Fatal(err)
	}
	var loaded oauthgrant.Response
	if err := decoder.Decode(&loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.Error != "" || loaded.Generation != 0 {
		t.Fatal("first login did not acquire an empty reserved grant")
	}
	if err := encoder.Encode(oauthgrant.Request{Action: "commit", GrantID: grant.ID, Generation: 0, Access: "host-private-access", Refresh: "host-private-refresh", Scope: "user:inference"}); err != nil {
		t.Fatal(err)
	}
	var committed oauthgrant.Response
	if err := decoder.Decode(&committed); err != nil {
		t.Fatal(err)
	}
	if committed.OK == nil || !*committed.OK {
		t.Fatal("broker did not commit first login")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := broker.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	bound := fixtureCustody(t, f.state).Entries[grant.ID].Binding
	if bound.Reserved || bound.TimeCreated == 0 || bound.CredentialID != reserved.CredentialID {
		t.Fatal("broker did not atomically publish completed first-login custody")
	}
	// Recovery must register custody before listening, without preparation.
	recovered := f.start(t)
	broker, done = runBroker(recovered)
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	conn, err = (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // broker shutdown owns the connection
	if err := json.NewEncoder(conn).Encode(oauthgrant.Request{Action: "load", GrantID: grant.ID}); err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(conn).Decode(&loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.Error != "" || loaded.Access != "host-private-access" || loaded.Generation != committed.Generation {
		t.Fatal("recovered broker lost its bound account")
	}
}

func TestOpenCodeGrantStartupRefusesInvalidBoundDatabase(t *testing.T) {
	for _, kind := range []string{"missing-database", "replaced-database", "unsupported-schema", "malformed-row"} {
		t.Run(kind, func(t *testing.T) {
			f := newGrantStartupFixture(t)
			store := f.start(t)
			grant := f.prepare(t, store, "tpc_preserved-g1")
			if _, err := store.Load(t.Context(), grant.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Commit(t.Context(), grant.ID, 0, "host-private-access", "host-private-refresh", nil, ""); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "missing-database":
				if err := os.Remove(f.database); err != nil {
					t.Fatal(err)
				}
			case "replaced-database":
				other := filepath.Join(f.home, "replacement.db")
				opencodetest.Store(t, other)
				if err := os.Rename(other, f.database); err != nil {
					t.Fatal(err)
				}
			case "unsupported-schema", "malformed-row":
				db, err := sql.Open("sqlite", f.database)
				if err != nil {
					t.Fatal(err)
				}
				if kind == "unsupported-schema" {
					_, err = db.ExecContext(t.Context(), "ALTER TABLE credential RENAME COLUMN value TO unsupported_value")
				} else {
					_, err = db.ExecContext(t.Context(), "UPDATE credential SET value = ? WHERE id = ?", `{"type":"oauth","access":"host-private-access"}`, grant.CredentialID)
				}
				if err := errors.Join(err, db.Close()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := newOpenCodeGrantStore(t.Context(), f.state, f.home, f.catalog, f.env, nil); err == nil {
				t.Fatal("startup forgot lost bound data")
			}
			if kind == "missing-database" {
				if _, err := store.ResolveOpenCodeDatabase(t.Context()); err == nil {
					t.Fatal("unbound preparation replaced an expected missing store")
				}
				if _, err := os.Stat(f.database); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("missing bound database was initialized")
				}
			}
		})
	}
}

func TestOpenCodeGrantPublicationFailureRetriesOnlyCustody(t *testing.T) {
	f := newGrantStartupFixture(t)
	store := f.start(t)
	grant := f.prepare(t, store, "tpc_publication-g1")
	if _, err := store.Load(t.Context(), grant.ID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.state, openCodeCustodyFile)
	backup := path + ".saved"
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), grant.ID, 0, "host-private-access", "host-private-refresh", nil, ""); err == nil {
		t.Fatal("publication failure was hidden")
	}
	nativeStore, err := opencodecredentials.Open(t.Context(), f.database, opencodecredentials.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := nativeStore.Close(); err != nil {
			t.Error(err)
		}
	})
	before, err := nativeStore.Bound(t.Context(), grant.CredentialID, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}
	f.prepare(t, store, "tpc_publication-g1")
	after, err := nativeStore.Bound(t.Context(), grant.CredentialID, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if before.Value.Raw() != after.Value.Raw() || before.TimeUpdated != after.TimeUpdated {
		t.Fatal("custody recovery replayed or rewrote the OAuth exchange")
	}
	if fixtureCustody(t, f.state).Entries[grant.ID].Binding.Reserved {
		t.Fatal("custody recovery did not finish first-login metadata")
	}
}

func TestOpenCodeGrantStartupPreservesDeletedAccountAndServesOtherGrants(t *testing.T) {
	f := newGrantStartupFixture(t)
	store := f.start(t)
	missing := f.prepare(t, store, "tpc_deleted-g1")
	if _, err := store.Load(t.Context(), missing.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), missing.ID, 0, "host-private-access", "host-private-refresh", nil, ""); err != nil {
		t.Fatal(err)
	}
	nativeStore, err := opencodecredentials.Open(t.Context(), f.database, opencodecredentials.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	value, err := opencodecredentials.ParseValue(`{"type":"oauth","methodID":"claude-max","access":"other-private-access","refresh":"other-private-refresh","expires":100}`)
	if err != nil {
		t.Fatal(err)
	}
	other, err := nativeStore.Create(t.Context(), opencodecredentials.CreateInput{IntegrationID: "anthropic", Value: value, Activate: true})
	if err := errors.Join(err, nativeStore.Close()); err != nil {
		t.Fatal(err)
	}
	healthy := f.prepare(t, store, "tpc_healthy-g1")
	if healthy.CredentialID != other.ID || healthy.CredentialID == missing.CredentialID {
		t.Fatal("healthy environment did not bind the other active account")
	}
	claudeDir := filepath.Join(f.home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"claude-private-access","refreshToken":"claude-private-refresh"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", f.database)
	if err != nil {
		t.Fatal(err)
	}
	result, err := db.ExecContext(t.Context(), "DELETE FROM credential WHERE id = ?", missing.CredentialID)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		t.Fatalf("delete bound account: rows=%d, err=%v", count, err)
	}
	custodyPath := filepath.Join(f.state, openCodeCustodyFile)
	before, err := os.ReadFile(custodyPath)
	if err != nil {
		t.Fatal(err)
	}
	recovered := f.start(t)
	if _, err := recovered.Load(t.Context(), missing.ID); !errors.Is(err, oauthgrant.ErrBoundCredentialMissing) {
		t.Fatalf("deleted binding was not retained: %v", err)
	}
	sentinels, err := oauthgrant.NewSentinelStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := recovered.PrepareOpenCode(t.Context(), "tpc_deleted-g1", "opencode-anthropic", *f.catalog.Services["opencode-anthropic"].OAuth, sentinels, "/broker.sock"); !errors.Is(err, oauthgrant.ErrBoundCredentialMissing) {
		t.Fatalf("preparation reselected the deleted account: %v", err)
	}
	after, err := os.ReadFile(custodyPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("recovery or preparation changed custody: %v", err)
	}
	minted, err := oauthgrant.NewMintStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the real Unix socket path within the platform length limit.
	dir, err := os.MkdirTemp("", "grant-deleted-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "broker.sock")
	broker, err := oauthgrant.Listen(t.Context(), socket, recovered, sentinels, minted)
	if err != nil {
		t.Fatal(err)
	}
	notices := make(chan protocol.Notice, 2)
	reporter := newCredentialNotices(func(notice protocol.Notice) { notices <- notice })
	broker.Notify = reporter.grant
	done := make(chan error, 1)
	go func() { done <- broker.Serve(t.Context()) }()
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	request := func(action, id string) oauthgrant.Response {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(conn).Encode(oauthgrant.Request{Action: action, GrantID: id}); err != nil {
			t.Fatal(err)
		}
		var response oauthgrant.Response
		err = json.NewDecoder(conn).Decode(&response)
		if err := errors.Join(err, conn.Close()); err != nil {
			t.Fatal(err)
		}
		return response
	}
	for i, action := range []string{"load", "acquire"} {
		response := request(action, missing.ID)
		if response.Error != "grant_unavailable" || response.Access != "" || response.Refresh != "" || response.Generation != 0 {
			t.Fatal("deleted grant returned a credential or accepted a lease")
		}
		if i == 0 {
			reported := <-notices
			if reported.Key != "grant-unavailable:"+missing.ID || reported.Cleared || !strings.Contains(reported.Detail, "bound OpenCode credential is missing") {
				t.Fatalf("deleted grant did not report its concrete failure: %+v", reported)
			}
			for _, secret := range []string{"host-private-access", "host-private-refresh", "other-private-access", "other-private-refresh", "claude-private-access", "claude-private-refresh"} {
				if strings.Contains(reported.Detail, secret) {
					t.Fatal("deleted credential notice exposed tokens")
				}
			}
		}
	}
	if response := request("load", healthy.ID); response.Error != "" || response.Access != "other-private-access" {
		t.Fatal("deleted account prevented the healthy native grant from being served")
	}
	if response := request("load", sandbox.GrantID("tpc_claude-g1", "anthropic")); response.Error != "" || response.Access != "claude-private-access" {
		t.Fatal("deleted native account prevented Claude file grant from being served")
	}
	select {
	case reported := <-notices:
		t.Fatalf("healthy grant changed the deleted account's notice: %s", reported.Key)
	default:
	}
	if err := sentinels.Delete("tpc_deleted-g1"); err != nil {
		t.Fatal(err)
	}
	if err := recovered.RetireOpenCode("tpc_deleted-g1"); err != nil {
		t.Fatal(err)
	}
	if _, held := fixtureCustody(t, f.state).Entries[missing.ID]; held {
		t.Fatal("deleted account prevented custody cleanup")
	}
	if response := request("load", healthy.ID); response.Error != "" || response.Access != "other-private-access" {
		t.Fatal("cleanup changed the healthy account")
	}
}

func TestOpenCodeGrantCustodyRetirementPreservesHostAccount(t *testing.T) {
	f := newGrantStartupFixture(t)
	store := f.start(t)
	grant := f.prepare(t, store, "tpc_retired-g1")
	if _, err := store.Load(t.Context(), grant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Commit(t.Context(), grant.ID, 0, "host-private-access", "host-private-refresh", nil, ""); err != nil {
		t.Fatal(err)
	}
	sentinels, err := oauthgrant.NewSentinelStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := sentinels.Delete("tpc_retired-g1"); err != nil {
		t.Fatal(err)
	}
	if err := store.RetireOpenCode("tpc_retired-g1"); err != nil {
		t.Fatal(err)
	}
	if len(fixtureCustody(t, f.state).Entries) != 0 {
		t.Fatal("retirement retained environment custody")
	}
	if _, err := store.Load(t.Context(), grant.ID); err == nil {
		t.Fatal("retired grant remained broker-addressable")
	}
	nativeStore, err := opencodecredentials.Open(t.Context(), f.database, opencodecredentials.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nativeStore.Bound(t.Context(), grant.CredentialID, "anthropic"); err != nil {
		t.Fatal("retirement deleted the host account", err)
	}
	if err := nativeStore.Close(); err != nil {
		t.Fatal(err)
	}
	newGrant := f.prepare(t, store, "tpc_retired-g2")
	if newGrant.CredentialID != grant.CredentialID {
		t.Fatal("new generation did not select the current host account")
	}
}

func TestOpenCodeGrantStartupRefusesForgottenCustody(t *testing.T) {
	f := newGrantStartupFixture(t)
	store := f.start(t)
	f.prepare(t, store, "tpc_custody-g1")
	if err := os.Remove(filepath.Join(f.state, openCodeCustodyFile)); err != nil {
		t.Fatal(err)
	}
	_, err := newOpenCodeGrantStore(t.Context(), f.state, f.home, f.catalog, f.env, nil)
	if err == nil || !strings.Contains(err.Error(), "no credential custody") {
		t.Fatal("startup forgot a prepared environment's native reservation", err)
	}
}

func TestOpenCodeGrantCustodyRejectsCatalogChangesAndMalformedDocuments(t *testing.T) {
	for _, kind := range []string{"version", "shape", "method", "removed-service", "secret-field", "private-mode"} {
		t.Run(kind, func(t *testing.T) {
			f := newGrantStartupFixture(t)
			store := f.start(t)
			grant := f.prepare(t, store, "tpc_catalog-g1")
			document := fixtureCustody(t, f.state)
			entry := document.Entries[grant.ID]
			switch kind {
			case "version":
				document.Version++
			case "shape":
				entry.Shape = sandbox.TokenShapeJWT
				document.Entries[grant.ID] = entry
			case "method":
				entry.Binding.Method = "unknown-method"
				document.Entries[grant.ID] = entry
			case "removed-service":
				delete(f.catalog.Services, "opencode-anthropic")
			}
			body, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "secret-field" {
				body = []byte(`{"version":1,"entries":{},"access":"host-private-access"}`)
			}
			path := filepath.Join(f.state, openCodeCustodyFile)
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if kind == "private-mode" {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err = newOpenCodeGrantStore(t.Context(), f.state, f.home, f.catalog, f.env, nil)
			if err == nil || strings.Contains(err.Error(), "host-private-access") {
				t.Fatal("invalid custody was accepted or exposed credential input")
			}
		})
	}
}

func TestOpenCodeGrantRequiresTheStoreOpenCodeCreated(t *testing.T) {
	f := newGrantStartupFixture(t)
	if err := os.Remove(f.database); err != nil {
		t.Fatal(err)
	}
	store := f.start(t)
	if _, err := store.ResolveOpenCodeDatabase(t.Context()); err == nil || !strings.Contains(err.Error(), f.database) || !strings.Contains(err.Error(), "run opencode once") {
		t.Fatalf("missing store not reported: %v", err)
	}
	if _, err := os.Stat(f.database); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the node created OpenCode's store: %v", err)
	}
}

func TestOpenCodeGrantUnboundExistingStoreRequiresNativeMigration(t *testing.T) {
	f := newGrantStartupFixture(t)
	if err := os.Remove(f.database); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", f.database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE old_native_data (value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := f.start(t)
	_, err = store.ResolveOpenCodeDatabase(context.Background())
	if err == nil || !strings.Contains(err.Error(), "start OpenCode V2") {
		t.Fatal("existing unsupported store was not left for native migration", err)
	}
}

func TestOpenCodeGrantRefusesAStoreOtherThanExistingGrantsAreBoundTo(t *testing.T) {
	f := newGrantStartupFixture(t)
	f.prepare(t, f.start(t), "tpc_moved-g1")
	other := filepath.Join(f.home, "other", "native.db")
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	opencodetest.Store(t, other)
	f.env = []string{"HOME=" + f.home, "PATH=" + openCodeReporting(t, f.home, other)}
	store := f.start(t)
	_, err := store.ResolveOpenCodeDatabase(t.Context())
	if err == nil || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), f.database) {
		t.Fatalf("a new grant may bind to %s beside grants bound to %s: %v", other, f.database, err)
	}
}

// OpenCode on the node host is optional (IDL 0111): without it a topic is
// prepared without an OpenCode grant, and no custody or sentinel is written.
func TestOpenCodeGrantIsSkippedWhenTheNodeHostHasNoOpenCode(t *testing.T) {
	f := newGrantStartupFixture(t)
	f.env = []string{"HOME=" + f.home, "PATH=" + t.TempDir()}
	store := f.start(t)
	sentinels, err := oauthgrant.NewSentinelStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	grant, brokered, err := store.PrepareOpenCode(t.Context(), "tpc_plain-g1", "opencode-anthropic", *f.catalog.Services["opencode-anthropic"].OAuth, sentinels, filepath.Join(f.state, "broker.sock"))
	if err != nil {
		t.Fatalf("a node without OpenCode failed preparation: %v", err)
	}
	if brokered || grant.ID != "" {
		t.Fatalf("a node without OpenCode brokered grant %+v", grant)
	}
	if _, err := os.Stat(filepath.Join(f.state, openCodeCustodyFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("custody was written for a skipped grant: %v", err)
	}
	held, err := sentinels.Held("tpc_plain-g1")
	if err != nil || len(held) != 0 {
		t.Fatalf("sentinels were minted for a skipped grant: %v %v", held, err)
	}
}

// A topic that already holds custody keeps its brokered login from the bound
// database when OpenCode later leaves the node's PATH.
func TestOpenCodeGrantHeldCustodySurvivesOpenCodeLeavingThePath(t *testing.T) {
	f := newGrantStartupFixture(t)
	first := f.prepare(t, f.start(t), "tpc_held-g1")
	f.env = []string{"HOME=" + f.home, "PATH=" + t.TempDir()}
	store := f.start(t)
	sentinels, err := oauthgrant.NewSentinelStore(f.state)
	if err != nil {
		t.Fatal(err)
	}
	grant, brokered, err := store.PrepareOpenCode(t.Context(), "tpc_held-g1", "opencode-anthropic", *f.catalog.Services["opencode-anthropic"].OAuth, sentinels, filepath.Join(f.state, "broker.sock"))
	if err != nil || !brokered {
		t.Fatalf("held custody was not prepared: brokered=%v err=%v", brokered, err)
	}
	if grant.CredentialID != first.CredentialID || grant.AccessSentinel != first.AccessSentinel {
		t.Fatal("held custody was rebound or reminted")
	}
}

// Only absence skips: an installed OpenCode without its store, or one that
// cannot run, still fails preparation.
func TestOpenCodeGrantFailsForAnInstalledOpenCodeItCannotUse(t *testing.T) {
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "opencode"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*testing.T, *grantStartupFixture){
		"no store": func(t *testing.T, f *grantStartupFixture) {
			if err := os.Remove(f.database); err != nil {
				t.Fatal(err)
			}
		},
		"cannot run": func(_ *testing.T, f *grantStartupFixture) {
			f.env = []string{"HOME=" + f.home, "PATH=" + broken}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGrantStartupFixture(t)
			mutate(t, &f)
			store := f.start(t)
			sentinels, err := oauthgrant.NewSentinelStore(f.state)
			if err != nil {
				t.Fatal(err)
			}
			_, brokered, err := store.PrepareOpenCode(t.Context(), "tpc_broken-g1", "opencode-anthropic", *f.catalog.Services["opencode-anthropic"].OAuth, sentinels, filepath.Join(f.state, "broker.sock"))
			if err == nil || brokered {
				t.Fatalf("an unusable installed OpenCode was skipped: brokered=%v err=%v", brokered, err)
			}
		})
	}
}
