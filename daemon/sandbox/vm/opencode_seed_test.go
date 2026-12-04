package vm

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
)

func TestOpenCodeGuestReseedSelectsStableRowAndPreservesOtherIntegrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guest.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `CREATE TABLE credential (id text PRIMARY KEY, integration_id text, label text NOT NULL, value text NOT NULL, connector_id text, method_id text, active integer, time_created integer NOT NULL, time_updated integer NOT NULL)`)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	seed := OpenCodeSeed{CredentialID: "cred_stable", Integration: "anthropic", Method: "claude-max", Access: "$MSB_OAUTH_ACCESS_fixture", Refresh: "$MSB_OAUTH_REFRESH_fixture", Expires: 123, Metadata: map[string]any{"scopes": []string{"user:inference"}}}
	if err := SeedOpenCodeGuest(t.Context(), path, seed); err != nil {
		t.Fatal(err)
	}
	store, err := opencodecredentials.Open(t.Context(), path, opencodecredentials.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	first, err := store.Active(t.Context(), "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	value, err := opencodecredentials.ParseValue(`{"type":"oauth","methodID":"claude-max","access":"guest-login","refresh":"guest-refresh","expires":124}`)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Create(t.Context(), opencodecredentials.CreateInput{IntegrationID: "anthropic", Value: value, Activate: true})
	if err != nil {
		t.Fatal(err)
	}
	openAI, err := store.Create(t.Context(), opencodecredentials.CreateInput{IntegrationID: "openai", Value: value, Activate: true})
	if err != nil {
		t.Fatal(err)
	}
	seed.Expires = 456
	if err := SeedOpenCodeGuest(t.Context(), path, seed); err != nil {
		t.Fatal(err)
	}
	selected, err := store.Active(t.Context(), "anthropic")
	if err != nil || selected.ID != first.ID || selected.TimeCreated != first.TimeCreated {
		t.Fatalf("reseed changed native row identity: %v", err)
	}
	oauth, err := selected.Value.OAuth()
	if err != nil || oauth.Access != seed.Access || oauth.Refresh != seed.Refresh || oauth.Expires != int64(seed.Expires) {
		t.Fatalf("native sentinel values changed: %v", err)
	}
	retained, err := store.Bound(t.Context(), other.ID, "anthropic")
	if err != nil || retained.Value.Raw() != other.Value.Raw() || retained.Active.Bool {
		t.Fatalf("competing account value changed or stayed selected: %v", err)
	}
	untouched, err := store.Active(t.Context(), "openai")
	if err != nil || untouched.ID != openAI.ID || untouched.Value.Raw() != openAI.Value.Raw() || untouched.TimeUpdated != openAI.TimeUpdated {
		t.Fatalf("other integration changed: %v", err)
	}
}

func TestOpenCodeGuestSeedRequiresRuntimeInitializedDatabase(t *testing.T) {
	seed := OpenCodeSeed{CredentialID: "cred_stable", Integration: "anthropic", Method: "claude-max", Access: "sentinel", Refresh: "sentinel-refresh", Metadata: map[string]any{}}
	if err := SeedOpenCodeGuest(t.Context(), filepath.Join(t.TempDir(), "absent.db"), seed); err == nil {
		t.Fatal("seed initialized a missing native database")
	}
}
