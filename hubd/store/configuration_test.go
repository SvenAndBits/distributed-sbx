package store

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

func configurationFixture() map[string]string {
	values := map[string]string{}
	for _, key := range ConfigurationKeys() {
		values[key] = ""
	}
	values["DISTRIBUTED_RELAY_HOST"] = "relay.example:31000"
	return values
}

func TestConfigurationKeepsAcceptedValuesAcrossRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "hub.db")
	s := openAt(t, path)
	accepted := configurationFixture()
	validate := func(values map[string]string) error {
		if values["DISTRIBUTED_RELAY_HOST"] != accepted["DISTRIBUTED_RELAY_HOST"] {
			return errors.New("wrong effective configuration")
		}
		return nil
	}
	first, err := s.ReconcileConfiguration(ctx, accepted, validate)
	if err != nil || len(first.Differences) != 0 {
		t.Fatalf("baseline: %+v, %v", first, err)
	}
	desired := maps.Clone(accepted)
	desired["DISTRIBUTED_RELAY_HOST"] = "other.example"
	pending, err := s.ReconcileConfiguration(ctx, desired, validate)
	if err != nil || len(pending.Differences) != 1 || !maps.Equal(pending.Accepted, accepted) {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path)
	reopened, err := s.Configuration(ctx)
	if err != nil || reopened.Revision != pending.Revision {
		t.Fatalf("restart lost mismatch: %+v, %v", reopened, err)
	}
	again, err := s.ReconcileConfiguration(ctx, desired, validate)
	if err != nil || again.Revision != pending.Revision {
		t.Fatalf("unchanged startup churned observation: %+v %v", again, err)
	}
	restored, err := s.ReconcileConfiguration(ctx, accepted, validate)
	if err != nil || len(restored.Differences) != 0 || !maps.Equal(restored.Accepted, accepted) {
		t.Fatalf("restore: %+v, %v", restored, err)
	}
}

// The GitHub OAuth app has no state behind it, so a hub registered one after
// its first start, or moved to another, uses it from the next start.
func TestConfigurationAdoptsAChangedGitHubClientID(t *testing.T) {
	ctx := t.Context()
	s, _ := open(t)
	var validated map[string]string
	validate := func(values map[string]string) error {
		validated = maps.Clone(values)
		return nil
	}
	accepted := configurationFixture()
	if _, err := s.ReconcileConfiguration(ctx, accepted, validate); err != nil {
		t.Fatal(err)
	}

	desired := maps.Clone(accepted)
	desired["DISTRIBUTED_GITHUB_CLIENT_ID"] = "Ov23app"
	adopted, err := s.ReconcileConfiguration(ctx, desired, validate)
	if err != nil || len(adopted.Differences) != 0 || adopted.Accepted["DISTRIBUTED_GITHUB_CLIENT_ID"] != "Ov23app" {
		t.Fatalf("a new client id was not adopted: %+v, %v", adopted, err)
	}
	if validated["DISTRIBUTED_GITHUB_CLIENT_ID"] != "Ov23app" {
		t.Fatalf("the candidate validated did not carry the adopted id: %v", validated)
	}

	// Registered at a GitHub the hub has not moved to yet: the ID waits with
	// the URLs, so the device flow keeps asking the accepted host for the
	// accepted app.
	moved := maps.Clone(desired)
	moved["DISTRIBUTED_GITHUB_WEB"] = "https://github.example"
	moved["DISTRIBUTED_GITHUB_CLIENT_ID"] = "Ov23enterprise"
	waiting, err := s.ReconcileConfiguration(ctx, moved, validate)
	pendingKeys := []string{}
	for _, difference := range waiting.Differences {
		pendingKeys = append(pendingKeys, difference.Key)
	}
	slices.Sort(pendingKeys)
	if err != nil || !slices.Equal(pendingKeys, []string{"DISTRIBUTED_GITHUB_CLIENT_ID", "DISTRIBUTED_GITHUB_WEB"}) ||
		waiting.Accepted["DISTRIBUTED_GITHUB_CLIENT_ID"] != "Ov23app" {
		t.Fatalf("an id for another GitHub was adopted ahead of its URL: %+v, %v", waiting, err)
	}

	// Adopted on its own, beside a change that stays pending: the client id is
	// used, the relay host is not.
	desired["DISTRIBUTED_GITHUB_CLIENT_ID"] = "Ov23other"
	desired["DISTRIBUTED_RELAY_HOST"] = "other.example"
	mixed, err := s.ReconcileConfiguration(ctx, desired, validate)
	if err != nil || len(mixed.Differences) != 1 || mixed.Differences[0].Key != "DISTRIBUTED_RELAY_HOST" ||
		mixed.Accepted["DISTRIBUTED_GITHUB_CLIENT_ID"] != "Ov23other" || mixed.Accepted["DISTRIBUTED_RELAY_HOST"] != accepted["DISTRIBUTED_RELAY_HOST"] {
		t.Fatalf("mixed change: %+v, %v", mixed, err)
	}

	// Removed from the environment, it is gone from the next start too.
	desired["DISTRIBUTED_GITHUB_CLIENT_ID"] = ""
	desired["DISTRIBUTED_RELAY_HOST"] = accepted["DISTRIBUTED_RELAY_HOST"]
	removed, err := s.ReconcileConfiguration(ctx, desired, validate)
	if err != nil || len(removed.Differences) != 0 || removed.Accepted["DISTRIBUTED_GITHUB_CLIENT_ID"] != "" {
		t.Fatalf("a removed client id was kept: %+v, %v", removed, err)
	}
}

func TestConfigurationRejectsInvalidBaselineWithoutRecordingIt(t *testing.T) {
	s, _ := open(t)
	_, err := s.ReconcileConfiguration(t.Context(), configurationFixture(), func(map[string]string) error { return errors.New("invalid") })
	if err == nil {
		t.Fatal("invalid baseline accepted")
	}
	status, err := s.Configuration(t.Context())
	if err != nil || status != nil {
		t.Fatalf("failed baseline was recorded: %+v, %v", status, err)
	}
}

func TestConfigurationDoesNotRebaselineDamagedState(t *testing.T) {
	for _, damage := range []string{
		"DELETE FROM hub_configuration",
		"UPDATE hub_configuration SET accepted_json='{}', desired_json='{}', observed_at='broken'",
		"UPDATE hub_configuration SET accepted_json='not-json'",
	} {
		t.Run(damage, func(t *testing.T) {
			s, _ := open(t)
			if _, err := s.writer.ExecContext(t.Context(), damage); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ReconcileConfiguration(t.Context(), configurationFixture(), func(map[string]string) error { return nil }); err == nil {
				t.Fatal("damaged configuration silently rebaselined")
			}
		})
	}
}
