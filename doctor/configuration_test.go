package doctor_test

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestConfigurationDoctorRestoresObservedFileWithoutApprovingState(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	s, err := store.Open(t.Context(), path, nil, store.DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	accepted := map[string]string{}
	for _, key := range store.ConfigurationKeys() {
		accepted[key] = ""
	}
	accepted["DISTRIBUTED_RELAY_HOST"] = "relay.example:31000"
	valid := func(map[string]string) error { return nil }
	if _, err := s.ReconcileConfiguration(t.Context(), accepted, valid); err != nil {
		t.Fatal(err)
	}
	desired := maps.Clone(accepted)
	desired["DISTRIBUTED_RELAY_HOST"] = "other.example:31000"
	if _, err := s.ReconcileConfiguration(t.Context(), desired, valid); err != nil {
		t.Fatal(err)
	}
	env, err := f.machine().Host.EnvPath(setup.Hub, setup.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.MergeEnv(env, map[string]string{"DISTRIBUTED_RELAY_HOST": desired["DISTRIBUTED_RELAY_HOST"], "KEEP_ME": "unchanged"}); err != nil {
		t.Fatal(err)
	}
	r := result(t, f.check(), "hubd.config.accepted")
	wantStatus(t, r, doctor.Warn)
	if r.Repair == nil || r.Repair.Apply == nil || r.Repair.Remedy != doctor.RestoreHubConfiguration {
		t.Fatalf("no executable repair: %+v", r.Repair)
	}
	if err := doctor.RestoreHubConfigurationFile(t.Context(), path, env, r.Repair.ConfigurationRevision, r.Repair.ConfigurationFileHash); err != nil {
		t.Fatal(err)
	}
	values, err := setup.ReadEnv(env)
	if err != nil || values["DISTRIBUTED_RELAY_HOST"] != accepted["DISTRIBUTED_RELAY_HOST"] || values["KEEP_ME"] != "unchanged" {
		t.Fatalf("restored file: %+v %v", values, err)
	}
	status, err := s.Configuration(t.Context())
	if err != nil || len(status.Differences) != 1 || !maps.Equal(status.Accepted, accepted) {
		t.Fatalf("doctor changed accepted state: %+v %v", status, err)
	}
	if err := doctor.RestoreHubConfigurationFile(t.Context(), path, env, r.Repair.ConfigurationRevision, r.Repair.ConfigurationFileHash); err == nil {
		t.Fatal("stale file repair was replayed")
	}
	if _, err := s.ReconcileConfiguration(t.Context(), accepted, valid); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, result(t, f.check(), "hubd.config.accepted"), doctor.Pass)
}

func TestConfigurationDoctorCanonicalizesFileCollections(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	s, err := store.Open(t.Context(), path, nil, store.DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	accepted := map[string]string{}
	for _, key := range store.ConfigurationKeys() {
		accepted[key] = ""
	}
	valid := func(map[string]string) error { return nil }
	if _, err := s.ReconcileConfiguration(t.Context(), accepted, valid); err != nil {
		t.Fatal(err)
	}
	desired := maps.Clone(accepted)
	desired["DISTRIBUTED_ORIGINS"] = "https://a.example,https://b.example"
	desired["DISTRIBUTED_REGISTRY_ORIGINS"] = "one.example=https://one.example,two.example=https://two.example"
	if _, err := s.ReconcileConfiguration(t.Context(), desired, valid); err != nil {
		t.Fatal(err)
	}
	env, err := f.machine().Host.EnvPath(setup.Hub, setup.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.MergeEnv(env, map[string]string{
		"DISTRIBUTED_ORIGINS":          "https://b.example, https://a.example, https://b.example",
		"DISTRIBUTED_REGISTRY_ORIGINS": "two.example=https://two.example, one.example=https://old.example, one.example=https://one.example",
	}); err != nil {
		t.Fatal(err)
	}
	r := result(t, f.check(), "hubd.config.accepted")
	if r.Repair == nil || r.Repair.Apply == nil {
		t.Fatalf("equivalent file input refused: %+v", r.Repair)
	}
	if err := doctor.RestoreHubConfigurationFile(t.Context(), path, env, r.Repair.ConfigurationRevision, r.Repair.ConfigurationFileHash); err != nil {
		t.Fatal(err)
	}
	values, err := setup.ReadEnv(env)
	if err != nil || values["DISTRIBUTED_ORIGINS"] != "" || values["DISTRIBUTED_REGISTRY_ORIGINS"] != "" {
		t.Fatalf("collections not restored: %+v %v", values, err)
	}
}

func TestConfigurationDoctorReportsAcceptedRelayInsteadOfPendingInput(t *testing.T) {
	for _, pending := range []string{"different.example", "invalid/host"} {
		t.Run(pending, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.root, "hub.db")
			hub(f, path)
			s, err := store.Open(t.Context(), path, nil, store.DefaultFleetApprovalLifetime)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			accepted := map[string]string{}
			for _, key := range store.ConfigurationKeys() {
				accepted[key] = ""
			}
			accepted["DISTRIBUTED_RELAY_HOST"] = "accepted.example"
			accepted["DISTRIBUTED_RELAY_SCHEME"] = "https"
			valid := func(map[string]string) error { return nil }
			if _, err := s.ReconcileConfiguration(t.Context(), accepted, valid); err != nil {
				t.Fatal(err)
			}
			desired := maps.Clone(accepted)
			desired["DISTRIBUTED_RELAY_HOST"] = pending
			if _, err := s.ReconcileConfiguration(t.Context(), desired, valid); err != nil {
				t.Fatal(err)
			}
			env, err := f.machine().Host.EnvPath(setup.Hub, setup.User)
			if err != nil {
				t.Fatal(err)
			}
			if err := setup.MergeEnv(env, map[string]string{"DISTRIBUTED_RELAY_HOST": pending}); err != nil {
				t.Fatal(err)
			}
			report := f.check()
			relay := result(t, report, "hubd.config.relay")
			wantStatus(t, relay, doctor.Pass)
			if !strings.Contains(relay.Observed, "accepted.example") || strings.Contains(relay.Observed, pending) {
				t.Fatalf("incorrect effective relay: %+v", relay)
			}
			wantStatus(t, result(t, report, "hubd.config.accepted"), doctor.Warn)
		})
	}
}

func TestConfigurationDoctorRefusesChangedInputsAndUnownedOverrides(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	s, err := store.Open(t.Context(), path, nil, store.DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	a := map[string]string{}
	for _, key := range store.ConfigurationKeys() {
		a[key] = ""
	}
	a["DISTRIBUTED_RELAY_HOST"] = "relay.example"
	valid := func(map[string]string) error { return nil }
	if _, err := s.ReconcileConfiguration(t.Context(), a, valid); err != nil {
		t.Fatal(err)
	}
	b := maps.Clone(a)
	b["DISTRIBUTED_RELAY_HOST"] = "changed.example"
	if _, err := s.ReconcileConfiguration(t.Context(), b, valid); err != nil {
		t.Fatal(err)
	}
	r := result(t, f.check(), "hubd.config.accepted")
	if r.Repair == nil || r.Repair.Apply != nil {
		t.Fatalf("invented environment-file authority: %+v", r.Repair)
	}
	env, err := f.machine().Host.EnvPath(setup.Hub, setup.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.MergeEnv(env, map[string]string{"DISTRIBUTED_RELAY_HOST": "changed.example"}); err != nil {
		t.Fatal(err)
	}
	r = result(t, f.check(), "hubd.config.accepted")
	if r.Repair == nil || r.Repair.Apply == nil {
		t.Fatal("no repair for matching file")
	}
	if err := setup.MergeEnv(env, map[string]string{"DISTRIBUTED_LOG": "debug"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := doctor.RestoreHubConfigurationFile(t.Context(), path, env, r.Repair.ConfigurationRevision, r.Repair.ConfigurationFileHash); err == nil {
		t.Fatal("concurrently edited file overwritten")
	}
	after, err := os.ReadFile(env)
	if err != nil || string(after) != string(before) {
		t.Fatal("stale repair changed file")
	}
}
