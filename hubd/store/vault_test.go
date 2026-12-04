package store

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func vaultSelection() vault.Selection {
	return vault.Selection{
		Enabled: true,
		Profiles: []vault.ProfileSelection{{
			Name: "dev",
			Profile: vault.Profile{
				GCP:     vault.GCPIdentity{ServiceAccount: "developer@sample-project.iam.gserviceaccount.com", DefaultProject: "sample-project"},
				Network: vault.Network{Allow: []string{"storage.googleapis.com", "iam.googleapis.com"}},
			},
		}},
		Registries: []vault.Registry{{
			Host: "us-docker.pkg.dev",
			GCP:  vault.GCPIdentity{ServiceAccount: "builder@sample-project.iam.gserviceaccount.com"},
		}},
	}
}

func vaultTopic(t *testing.T, s *Store, id string) {
	t.Helper()
	if _, err := createTestTopic(t.Context(), s, Topic{ID: id, NodeID: "nod_1", ProjectID: testProject(t, s, "owner/vault")}); err != nil {
		t.Fatal(err)
	}
}

func replaceVault(t *testing.T, s *Store, topicID string, revision int64, selection vault.Selection) vault.Status {
	t.Helper()
	status, err := s.ReplaceTopicVault(t.Context(), topicID, revision, selection)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func currentVaultGrant(t *testing.T, status vault.Status, kind, key string) vault.Grant {
	t.Helper()
	for _, grant := range status.Grants {
		if !grant.Retired && grant.Kind == kind && grant.Name+grant.Host == key {
			return grant
		}
	}
	t.Fatalf("missing current %s grant %s in %+v", kind, key, status)
	return vault.Grant{}
}

func assertVaultAccess(t *testing.T, s *Store, nodeID, topicID, grantID string, epoch uint64, agent, build bool) {
	t.Helper()
	_, agentErr := s.ResolveAgentVaultGrant(t.Context(), nodeID, topicID, grantID, epoch)
	_, buildErr := s.ResolveBuildVaultGrant(t.Context(), nodeID, topicID, "us-docker.pkg.dev")
	for _, result := range []struct {
		name string
		want bool
		err  error
	}{{"agent", agent, agentErr}, {"build", build, buildErr}} {
		if result.want && result.err != nil {
			t.Fatalf("%s access: %v", result.name, result.err)
		}
		if !result.want && !errors.Is(result.err, ErrVaultDenied) {
			t.Fatalf("%s access = %v, want ErrVaultDenied", result.name, result.err)
		}
	}
}

func TestVaultDefaultsAndPinnedRuntimeSnapshots(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	initial, err := s.TopicVault(t.Context(), "topic")
	if err != nil || initial.Revision != 0 || initial.Enabled || len(initial.Grants) != 0 {
		t.Fatalf("initial = %+v, %v", initial, err)
	}
	selection := vaultSelection()
	status := replaceVault(t, s, "topic", 0, selection)
	agent := currentVaultGrant(t, status, vault.AgentGrant, "dev")
	build := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev")
	assertVaultAccess(t, s, "nod_1", "topic", agent.ID, 0, true, true)

	// A caller can modify/remove its source config without touching stored grants.
	selection.Profiles[0].Profile.GCP.ServiceAccount = "changed@sample-project.iam.gserviceaccount.com"
	selection.Profiles = nil
	selection.Registries = nil
	unchanged, err := s.TopicVault(t.Context(), "topic")
	if err != nil || !reflect.DeepEqual(status, unchanged) {
		t.Fatalf("source mutation changed approval: %+v, %v", unchanged, err)
	}

	selection = vaultSelection()
	selection.Profiles[0].Profile.Network.Allow = []string{
		"STORAGE.GOOGLEAPIS.COM", "iam.googleapis.com", "storage.googleapis.com",
	}
	// Provisioning-only changes need no output and cannot retarget runtime auth.
	selection.Profiles[0].Profile.GCP.Create = true
	selection.Profiles[0].Profile.GCP.Bindings = []vault.IAMBinding{{Role: "roles/viewer", Project: "sample-project"}}
	selection.Registries[0].GCP.Create = true
	selection.Registries[0].Terraform.Output = "different.tf"
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if got := currentVaultGrant(t, status, vault.AgentGrant, "dev"); !reflect.DeepEqual(agent, got) {
		t.Fatalf("equivalent runtime approval changed: %+v -> %+v", agent, got)
	}
	if got := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev"); !reflect.DeepEqual(build, got) {
		t.Fatalf("build provisioning changed runtime approval: %+v", got)
	}
	if status.Revision != 2 {
		t.Fatalf("revision = %d", status.Revision)
	}
}

func TestVaultReplacementNeverRetargetsAnOldID(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"account", "project", "hosts", "remove-and-readd"} {
		t.Run(change, func(t *testing.T) {
			s, _ := open(t)
			vaultTopic(t, s, "topic")
			selection := vaultSelection()
			status := replaceVault(t, s, "topic", 0, selection)
			old := currentVaultGrant(t, status, vault.AgentGrant, "dev")
			switch change {
			case "account":
				selection.Profiles[0].Profile.GCP.ServiceAccount = "another@sample-project.iam.gserviceaccount.com"
			case "project":
				selection.Profiles[0].Profile.GCP.DefaultProject = "another-project"
			case "hosts":
				selection.Profiles[0].Profile.Network.Allow = append(selection.Profiles[0].Profile.Network.Allow, "compute.googleapis.com")
			case "remove-and-readd":
				status = replaceVault(t, s, "topic", status.Revision, vault.Selection{})
			}
			status = replaceVault(t, s, "topic", status.Revision, selection)
			next := currentVaultGrant(t, status, vault.AgentGrant, "dev")
			if old.ID == next.ID {
				t.Fatal("changed runtime approval reused the old ID")
			}
			assertVaultAccess(t, s, "nod_1", "topic", old.ID, 0, false, true)
			assertVaultAccess(t, s, "nod_1", "topic", next.ID, 0, true, true)
		})
	}
}

func TestVaultAgentSwitchesDoNotAffectBuilds(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	selection := vaultSelection()
	status := replaceVault(t, s, "topic", 0, selection)
	id := currentVaultGrant(t, status, vault.AgentGrant, "dev").ID
	selection.Enabled = false
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if len(status.Grants) != 2 || currentVaultGrant(t, status, vault.AgentGrant, "dev").ID != id {
		t.Fatalf("master disable discarded selections: %+v", status)
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, false, true)
	selection.Enabled = true
	status = replaceVault(t, s, "topic", status.Revision, selection)
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, true, true)
	// Withdrawing the profile is the only way to stop it issuing, and the grant
	// it retires never comes back: reselecting it is a new approval.
	withdrawn := selection
	withdrawn.Profiles = nil
	status = replaceVault(t, s, "topic", status.Revision, withdrawn)
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, false, true)
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if currentVaultGrant(t, status, vault.AgentGrant, "dev").ID == id {
		t.Fatal("a withdrawn profile was resurrected under its old grant")
	}
}

func TestVaultMultipleProfilesAndBuildReplacement(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	selection := vaultSelection()
	second := selection.Profiles[0]
	second.Name = "prod"
	second.Profile.GCP.ServiceAccount = "production@sample-project.iam.gserviceaccount.com"
	selection.Profiles = append(selection.Profiles, second)
	status := replaceVault(t, s, "topic", 0, selection)
	for _, name := range []string{"dev", "prod"} {
		grant := currentVaultGrant(t, status, vault.AgentGrant, name)
		assertVaultAccess(t, s, "nod_1", "topic", grant.ID, 0, true, true)
	}
	oldBuild := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev")
	// A build ID cannot be used to obtain a general agent credential.
	assertVaultAccess(t, s, "nod_1", "topic", oldBuild.ID, 0, false, true)
	selection.Enabled = false
	selection.Registries[0].GCP.ServiceAccount = "new-builder@sample-project.iam.gserviceaccount.com"
	status = replaceVault(t, s, "topic", status.Revision, selection)
	build, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", "us-docker.pkg.dev")
	if err != nil || build.ID == oldBuild.ID || build.GCP.ServiceAccount != selection.Registries[0].GCP.ServiceAccount {
		t.Fatalf("replaced build = %+v, %v", build, err)
	}
	selection.Registries = nil
	replaceVault(t, s, "topic", status.Revision, selection)
	assertVaultAccess(t, s, "nod_1", "topic", currentVaultGrant(t, status, vault.AgentGrant, "dev").ID, 0, false, false)
}

func TestVaultOwnershipPlacementAndLifecycle(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	vaultTopic(t, s, "topic")
	vaultTopic(t, s, "other-topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	id := currentVaultGrant(t, status, vault.AgentGrant, "dev").ID
	assertVaultAccess(t, s, "nod_other", "topic", id, 0, false, false)
	assertVaultAccess(t, s, "nod_1", "other-topic", id, 0, false, false)
	assertVaultAccess(t, s, "nod_1", "missing", id, 0, false, false)
	for _, topic := range []string{"missing"} {
		if _, err := s.ReplaceTopicVault(t.Context(), topic, 0, vaultSelection()); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("approve %s = %v", topic, err)
		}
		if _, err := s.TopicVault(t.Context(), topic); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("read %s = %v", topic, err)
		}
	}
	stopped := true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Stopped: &stopped}); err != nil {
		t.Fatal(err)
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, true, true)
	archived := true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, 1, false, false)
	archivedStatus, err := s.TopicVault(t.Context(), "topic")
	if err != nil || !archivedStatus.Archived || !reflect.DeepEqual(status.Grants, archivedStatus.Grants) {
		t.Fatalf("archive lost grants: %+v, %v", archivedStatus, err)
	}
	archived = false
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, 1, true, true)
}

func TestVaultResetRetainsApproval(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	created := createSandboxTopic(t, s, "topic")
	ready := makeReady(t, s, created.TopicID, "op_1")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	if _, err := s.IntendLifecycle(t.Context(), "topic", lifecycle.KindRecreate, "op_reset", ready.Revision); err != nil {
		t.Fatal(err)
	}
	got, err := s.TopicVault(t.Context(), "topic")
	if err != nil || !reflect.DeepEqual(status, got) {
		t.Fatalf("reset changed approvals: %+v, %v", got, err)
	}
	assertVaultAccess(t, s, "nod_1", "topic", currentVaultGrant(t, got, vault.AgentGrant, "dev").ID, 0, true, true)
}

func TestVaultRevisionConflictIsAtomic(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			_, err := s.ReplaceTopicVault(t.Context(), "topic", status.Revision, vault.Selection{})
			results <- err
		})
	}
	wg.Wait()
	close(results)
	success, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrVaultRevision):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success = %d, conflicts = %d", success, conflicts)
	}
	got, err := s.TopicVault(t.Context(), "topic")
	if err != nil || got.Revision != 2 || got.Enabled || len(got.Grants) != 0 {
		t.Fatalf("post-conflict status = %+v, %v", got, err)
	}
}

func TestVaultResidualExpirySurvivesReplacementAndRemoval(t *testing.T) {
	t.Parallel()
	s, now := open(t)
	vaultTopic(t, s, "topic")
	selection := vaultSelection()
	status := replaceVault(t, s, "topic", 0, selection)
	old := currentVaultGrant(t, status, vault.AgentGrant, "dev")
	build := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev")
	expires := now.Add(15 * time.Minute)
	for _, grant := range []vault.Grant{old, build} {
		if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", grant.ID, expires); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", grant.ID, expires.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	selection.Profiles[0].Profile.GCP.DefaultProject = "another-project"
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if len(status.Grants) != 3 {
		t.Fatalf("replacement lost residual evidence: %+v", status)
	}
	status = replaceVault(t, s, "topic", status.Revision, vault.Selection{})
	if len(status.Grants) != 2 {
		t.Fatalf("removal lost residual evidence: %+v", status)
	}
	for _, grant := range status.Grants {
		if !grant.Retired || grant.IssuedUntil != Stamp(expires) {
			t.Fatalf("residual = %+v", grant)
		}
	}
	assertVaultAccess(t, s, "nod_1", "topic", old.ID, 0, false, false)
	// Evidence recording itself is not issuance authorization and can extend a
	// retired record if an upstream operation had already completed.
	expires = expires.Add(time.Second)
	if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", old.ID, expires); err != nil {
		t.Fatal(err)
	}
	*now = expires
	status, err := s.TopicVault(t.Context(), "topic")
	if err != nil || len(status.Grants) != 0 {
		t.Fatalf("expired evidence still visible: %+v, %v", status, err)
	}
	replaceVault(t, s, "topic", status.Revision, vault.Selection{})
	var remaining int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_vault_grants WHERE topic_id = ?", "topic").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("retired records not pruned: %d, %v", remaining, err)
	}
}

func TestVaultPersistsAndTopicDeletionCascades(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	createSandboxTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	id := currentVaultGrant(t, status, vault.AgentGrant, "dev").ID
	if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", id, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	retained := vaultSelection()
	retained.Enabled = false
	retained.Profiles = nil
	status = replaceVault(t, s, "topic", status.Revision, retained)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path)
	got, err := s.TopicVault(t.Context(), "topic")
	if err != nil || !reflect.DeepEqual(status, got) {
		t.Fatalf("reopen = %+v, %v", got, err)
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, false, true)
	if deleted, err := s.ForgetTopic(t.Context(), "topic", "nod_1"); err != nil || !deleted {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	for _, table := range []string{"topic_vault", "topic_vault_grants"} {
		var count int
		if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table+" WHERE topic_id = ?", "topic").Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s retained %d rows: %v", table, count, err)
		}
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, false, false)
	if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", id, time.Now().Add(time.Hour)); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("record deleted grant = %v", err)
	}
}

func TestVaultExpiryValidationAndPrecision(t *testing.T) {
	t.Parallel()
	s, now := open(t)
	vaultTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	id := currentVaultGrant(t, status, vault.AgentGrant, "dev").ID
	for _, expiry := range []time.Time{*now, now.Add(-time.Second), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", id, expiry); !errors.Is(err, ErrVaultInvalid) {
			t.Fatalf("invalid expiry %s = %v", expiry, err)
		}
	}
	for _, revision := range []int64{-1, math.MaxInt64} {
		if _, err := s.ReplaceTopicVault(t.Context(), "topic", revision, vault.Selection{}); !errors.Is(err, ErrVaultInvalid) {
			t.Fatalf("invalid revision %d = %v", revision, err)
		}
	}
	expiry := now.Add(time.Minute + time.Nanosecond)
	if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", id, expiry); err != nil {
		t.Fatal(err)
	}
	got, err := s.TopicVault(t.Context(), "topic")
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != status.Revision || currentVaultGrant(t, got, vault.AgentGrant, "dev").IssuedUntil != Stamp(now.Add(time.Minute+time.Millisecond)) {
		t.Fatalf("expiry precision/revision = %+v", got)
	}
	if err := s.RecordVaultIssuedExpiry(t.Context(), "other-topic", id, expiry); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("wrong topic expiry record = %v", err)
	}
}

func TestVaultRuntimeValidationAndExactBuildHosts(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	for _, invalid := range []string{"duplicate-name", "invalid-name", "account", "project", "network", "suffix-registry", "conflicting-host", "conflicting-default"} {
		t.Run(invalid, func(t *testing.T) {
			selection := vaultSelection()
			switch invalid {
			case "duplicate-name":
				selection.Profiles = append(selection.Profiles, selection.Profiles[0])
			case "invalid-name":
				selection.Profiles[0].Name = "--dev"
			case "account":
				selection.Profiles[0].Profile.GCP.ServiceAccount = "human@example.com"
			case "project":
				selection.Profiles[0].Profile.GCP.DefaultProject = "../project"
			case "network":
				selection.Profiles[0].Profile.Network.Allow = []string{"public"}
			case "suffix-registry":
				selection.Registries[0].Host = ".pkg.dev"
			case "conflicting-host", "conflicting-default":
				other := selection.Registries[0]
				other.Host = "US-DOCKER.PKG.DEV"
				if invalid == "conflicting-host" {
					other.GCP.ServiceAccount = "another@sample-project.iam.gserviceaccount.com"
				} else {
					other.GCP.DefaultProject = "another-project"
				}
				selection.Registries = append(selection.Registries, other)
			}
			if _, err := s.ReplaceTopicVault(t.Context(), "topic", status.Revision, selection); !errors.Is(err, ErrVaultInvalid) {
				t.Fatalf("invalid selection = %v", err)
			}
			got, err := s.TopicVault(t.Context(), "topic")
			if err != nil || !reflect.DeepEqual(status, got) {
				t.Fatalf("invalid edit changed persisted approval: %+v, %v", got, err)
			}
		})
	}
	selection := vaultSelection()
	selection.Registries = append(selection.Registries, selection.Registries[0])
	selection.Registries[0].Host = "US-DOCKER.PKG.DEV"
	selection.Profiles[0].Profile.Network.Allow = []string{"API.EXAMPLE.COM:00443", "api.example.com:443"}
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if len(status.Grants) != 2 || !reflect.DeepEqual(currentVaultGrant(t, status, vault.AgentGrant, "dev").Network.Allow, []string{"api.example.com:443"}) {
		t.Fatalf("canonicalization = %+v", status)
	}
	if _, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", "US-DOCKER.PKG.DEV"); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"child.us-docker.pkg.dev", "us-docker.pkg.dev:443", "other.pkg.dev"} {
		if _, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", host); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("nonmatching host %s = %v", host, err)
		}
	}
	for _, host := range []string{".pkg.dev", "https://us-docker.pkg.dev", "127.0.0.1", "host", "us-docker.pkg.dev:0"} {
		if _, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", host); !errors.Is(err, ErrVaultInvalid) {
			t.Fatalf("invalid host %s = %v", host, err)
		}
	}
}

func createWithVault(t *testing.T, s *Store, topic Topic) (string, error) {
	t.Helper()
	created, err := s.CreateTopicLifecycle(t.Context(), topic, "op_"+topic.ID, ExecutionProfile{})
	return created.TopicID, err
}

func assertNoVaultCreation(t *testing.T, s *Store, topicID string) {
	t.Helper()
	if _, found, err := s.FindTopic(t.Context(), topicID); err != nil || found {
		t.Fatalf("rejected topic exists = %v, %v", found, err)
	}
	for _, table := range []string{"topic_vault", "topic_vault_grants", "topic_lifecycles", "topic_operations"} {
		var count int
		if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table+" WHERE topic_id = ?", topicID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("rejected creation left %d %s rows: %v", count, table, err)
		}
	}
}

func TestVaultCreationApprovalAndExactReplay(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	topic := Topic{ID: "initial", NodeID: "nod_1", ProjectID: testProject(t, s, "owner/vault"), CreateRequestID: "request", Vault: vaultSelection()}
	created, err := createWithVault(t, s, topic)
	if err != nil || created != topic.ID {
		t.Fatalf("create = %s, %v", created, err)
	}
	status, err := s.TopicVault(t.Context(), created)
	if err != nil || status.Revision != 1 || !status.Enabled || len(status.Grants) != 2 {
		t.Fatalf("initial approval = %+v, %v", status, err)
	}
	assertVaultAccess(t, s, "nod_1", created, currentVaultGrant(t, status, vault.AgentGrant, "dev").ID, 0, true, true)
	var canonical string
	if err := s.writer.QueryRowContext(t.Context(), "SELECT create_vault FROM topics WHERE id = ?", created).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"serviceAccount", "defaultProject", "iam.googleapis.com", "us-docker.pkg.dev"} {
		if !strings.Contains(canonical, field) {
			t.Fatalf("initial snapshot missing %s: %s", field, canonical)
		}
	}
	// Equivalent approvals need no generator output, and order/case/duplicates
	// do not make a new request or a new runtime identity.
	topic.ID = "retry"
	topic.Vault.Profiles[0].Profile.GCP.Create = true
	topic.Vault.Profiles[0].Profile.GCP.Bindings = []vault.IAMBinding{{Role: "roles/viewer", Project: "sample-project"}}
	topic.Vault.Profiles[0].Profile.Network.Allow = []string{"IAM.GOOGLEAPIS.COM", "storage.googleapis.com", "iam.googleapis.com"}
	topic.Vault.Registries = append(topic.Vault.Registries, topic.Vault.Registries[0])
	topic.Vault.Registries[0].GCP.Create = true
	recovered, err := createWithVault(t, s, topic)
	if err != nil || recovered != created {
		t.Fatalf("equivalent replay = %s, %v", recovered, err)
	}
	got, err := s.TopicVault(t.Context(), created)
	if err != nil || !reflect.DeepEqual(status, got) {
		t.Fatalf("replay changed IDs/approval: %+v, %v", got, err)
	}
	assertNoVaultCreation(t, s, topic.ID)
	pending, err := s.PendingLifecycleDeliveries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].TopicID != created || pending[0].OperationID != "op_initial" {
		t.Fatalf("replay changed preparation: %+v", pending)
	}
	// Replay compares the accepted creation, never the operator's later edits,
	// and never restores an approval that the operator has since withdrawn.
	edited := replaceVault(t, s, created, status.Revision, vault.Selection{})
	if recovered, err := createWithVault(t, s, topic); err != nil || recovered != created {
		t.Fatalf("replay after withdrawal = %s, %v", recovered, err)
	}
	got, err = s.TopicVault(t.Context(), created)
	if err != nil || !reflect.DeepEqual(edited, got) {
		t.Fatalf("replay restored withdrawn approvals: %+v, %v", got, err)
	}
}

func TestVaultCreationChangedSelectionConflicts(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"enabled", "profile", "account", "project", "network", "registry-host", "registry-account", "registry-default", "remove"} {
		s, _ := open(t)
		topic := Topic{ID: "initial", NodeID: "nod_1", ProjectID: testProject(t, s, "owner/vault"), CreateRequestID: "request", Vault: vaultSelection()}
		if _, err := createWithVault(t, s, topic); err != nil {
			t.Fatal(err)
		}
		before, err := s.TopicVault(t.Context(), topic.ID)
		if err != nil {
			t.Fatal(err)
		}
		topic.ID = "conflict"
		switch change {
		case "enabled":
			topic.Vault.Enabled = false
		case "profile":
			topic.Vault.Profiles[0].Name = "other"
		case "account":
			topic.Vault.Profiles[0].Profile.GCP.ServiceAccount = "another@sample-project.iam.gserviceaccount.com"
		case "project":
			topic.Vault.Profiles[0].Profile.GCP.DefaultProject = "another-project"
		case "network":
			topic.Vault.Profiles[0].Profile.Network.Allow = []string{"compute.googleapis.com"}
		case "registry-host":
			topic.Vault.Registries[0].Host = "eu-docker.pkg.dev"
		case "registry-account":
			topic.Vault.Registries[0].GCP.ServiceAccount = "another@sample-project.iam.gserviceaccount.com"
		case "registry-default":
			topic.Vault.Registries[0].GCP.DefaultProject = "another-project"
		case "remove":
			topic.Vault = vault.Selection{}
		}
		if _, err := createWithVault(t, s, topic); !errors.Is(err, ErrCreateRequestConflict) {
			t.Fatalf("%s conflict = %v", change, err)
		}
		assertNoVaultCreation(t, s, topic.ID)
		after, err := s.TopicVault(t.Context(), "initial")
		if err != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("conflict changed initial approval: %+v, %v", after, err)
		}
	}
}

func TestVaultCreationRejectsAdhocApprovalAndInvalidSnapshots(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"adhoc-enabled", "adhoc-profile", "adhoc-registry", "invalid-project"} {
		s, _ := open(t)
		topic := Topic{ID: "rejected", NodeID: "nod_1", Vault: vaultSelection()}
		switch mode {
		case "adhoc-enabled":
			topic.Vault = vault.Selection{Enabled: true}
		case "adhoc-profile":
			topic.Vault.Enabled = false
			topic.Vault.Registries = nil
		case "adhoc-registry":
			topic.Vault.Enabled = false
			topic.Vault.Profiles = nil
		case "invalid-project":
			topic.ProjectID = testProject(t, s, "owner/vault")
			topic.Vault.Profiles[0].Profile.GCP.ServiceAccount = "human@example.com"
		}
		if _, err := createWithVault(t, s, topic); !errors.Is(err, ErrVaultInvalid) {
			t.Fatalf("%s creation = %v", mode, err)
		}
		assertNoVaultCreation(t, s, topic.ID)
	}
}

func TestVaultCreationEmptyDefaults(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	topic := Topic{ID: "initial", NodeID: "nod_1", CreateRequestID: "request"}
	if _, err := createWithVault(t, s, topic); err != nil {
		t.Fatal(err)
	}
	var canonical string
	if err := s.writer.QueryRowContext(t.Context(), "SELECT create_vault FROM topics WHERE id = ?", topic.ID).Scan(&canonical); err != nil || canonical != `{"enabled":false,"grants":[]}` {
		t.Fatalf("empty creation snapshot = %q, %v", canonical, err)
	}
	var count int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_vault WHERE topic_id = ?", topic.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("empty selection persisted approval row: %d, %v", count, err)
	}
	status, err := s.TopicVault(t.Context(), topic.ID)
	if err != nil || status.Revision != 0 || status.Enabled || len(status.Grants) != 0 {
		t.Fatalf("empty sandbox = %+v, %v", status, err)
	}
	topic.ID = "retry"
	topic.Vault = vault.Selection{Profiles: []vault.ProfileSelection{}, Registries: []vault.Registry{}}
	if id, err := createWithVault(t, s, topic); err != nil || id != "initial" {
		t.Fatalf("explicit empty replay = %s, %v", id, err)
	}
}

func TestVaultLifecyclePreparationRequiresAtomicApproval(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	// Real SQLite constraints assert ordering and force an error after approvals
	// have been inserted, proving the encompassing creation transaction rolls back.
	if _, err := s.writer.ExecContext(t.Context(), `
		CREATE TRIGGER require_initial_vault BEFORE INSERT ON topic_operations BEGIN
			SELECT CASE WHEN
				(SELECT COUNT(*) FROM topic_vault WHERE topic_id = NEW.topic_id AND enabled = 1 AND revision = 1) <> 1
				OR (SELECT COUNT(*) FROM topic_vault_grants WHERE topic_id = NEW.topic_id AND retired = 0) <> 2
			THEN RAISE(ABORT, 'preparation missing initial approvals') END;
			SELECT CASE WHEN NEW.topic_id = 'rejected' THEN RAISE(ABORT, 'operation rejected after approval') END;
		END`); err != nil {
		t.Fatal(err)
	}
	topic := Topic{ID: "initial", NodeID: "nod_1", ProjectID: testProject(t, s, "owner/vault"), Vault: vaultSelection()}
	if _, err := createWithVault(t, s, topic); err != nil {
		t.Fatalf("operation did not see its approvals: %v", err)
	}
	pending, err := s.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 || pending[0].TopicID != topic.ID {
		t.Fatalf("initial delivery = %+v, %v", pending, err)
	}
	topic.ID = "rejected"
	if _, err := createWithVault(t, s, topic); err == nil || !strings.Contains(err.Error(), "operation rejected after approval") {
		t.Fatalf("late creation failure = %v", err)
	}
	assertNoVaultCreation(t, s, topic.ID)
	pending, err = s.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 || pending[0].TopicID != "initial" {
		t.Fatalf("failed creation changed delivery queue: %+v, %v", pending, err)
	}
}

func TestVaultCreationApprovalWriteFailureRollsBackTopic(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	// Agent grants sort before build grants. Fail the second grant's real SQL
	// insertion so a partial approval cannot leave behind a topic or operation.
	if _, err := s.writer.ExecContext(t.Context(), `
		CREATE TRIGGER reject_build_approval BEFORE INSERT ON topic_vault_grants
		WHEN NEW.kind = 'build' BEGIN
			SELECT RAISE(ABORT, 'build approval rejected');
		END`); err != nil {
		t.Fatal(err)
	}
	topic := Topic{ID: "rejected", NodeID: "nod_1", ProjectID: testProject(t, s, "owner/vault"), Vault: vaultSelection()}
	if _, err := createWithVault(t, s, topic); err == nil || !strings.Contains(err.Error(), "build approval rejected") {
		t.Fatalf("approval write failure = %v", err)
	}
	assertNoVaultCreation(t, s, topic.ID)
}

func TestVaultAccessEpochSurvivesOfflineArchiveAndUnarchive(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	enrolFixtureNode(t, s, "nod_1")
	topic := Topic{ID: "topic", NodeID: "nod_1", ProjectID: testProject(t, s, "owner/vault"), Vault: vaultSelection()}
	if _, err := createTestTopic(t.Context(), s, topic); err != nil {
		t.Fatal(err)
	}
	initial, err := s.TopicVault(t.Context(), topic.ID)
	if err != nil || initial.AccessEpoch != 0 {
		t.Fatalf("initial epoch = %+v, %v", initial, err)
	}
	id := currentVaultGrant(t, initial, vault.AgentGrant, "dev").ID
	assertVaultAccess(t, s, "nod_1", "topic", id, initial.AccessEpoch, true, true)
	archived := true
	for range 2 {
		if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
			t.Fatal(err)
		}
		status, err := s.TopicVault(t.Context(), topic.ID)
		if err != nil || status.AccessEpoch != 1 || status.Revision != initial.Revision || !status.Archived || !reflect.DeepEqual(initial.Grants, status.Grants) {
			t.Fatalf("archive/duplicate archive = %+v, %v", status, err)
		}
		assertVaultAccess(t, s, "nod_1", "topic", id, status.AccessEpoch, false, false)
	}
	archived = false
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	// There is no node notification in this scenario. Reopen the real database
	// before the old VM next presents the epoch bound to its existing bearer.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path)
	current, err := s.TopicVault(t.Context(), topic.ID)
	if err != nil || current.AccessEpoch != 1 || current.Archived || !reflect.DeepEqual(initial.Grants, current.Grants) {
		t.Fatalf("unarchive/reopen = %+v, %v", current, err)
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, initial.AccessEpoch, false, true)
	assertVaultAccess(t, s, "nod_1", "topic", id, current.AccessEpoch, true, true)
	archived = true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	current, err = s.TopicVault(t.Context(), topic.ID)
	if err != nil || current.AccessEpoch != 2 {
		t.Fatalf("second actual archive = %+v, %v", current, err)
	}
}

func TestVaultSelectionEditsPreserveAccessEpoch(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	vaultTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	archived := true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	selection := vaultSelection()
	selection.Enabled = false
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if status.AccessEpoch != 1 || !status.Archived {
		t.Fatalf("edit while archived = %+v", status)
	}
	archived = false
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	for _, next := range []vault.Selection{{}, vaultSelection(), vaultSelection()} {
		status = replaceVault(t, s, "topic", status.Revision, next)
		if status.AccessEpoch != 1 || status.Archived {
			t.Fatalf("selection edit reset epoch: %+v", status)
		}
	}
	id := currentVaultGrant(t, status, vault.AgentGrant, "dev").ID
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, false, true)
	assertVaultAccess(t, s, "nod_1", "topic", id, 1, true, true)
}

func TestVaultFirstArchiveWithoutApprovalCreatesEpochFence(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	vaultTopic(t, s, "topic")
	var count int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_vault WHERE topic_id = 'topic'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("precondition: unexpected approval row = %d, %v", count, err)
	}
	archived := true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	status, err := s.TopicVault(t.Context(), "topic")
	if err != nil || status.AccessEpoch != 1 || status.Revision != 0 || status.Enabled || !status.Archived || len(status.Grants) != 0 {
		t.Fatalf("first archive without approvals = %+v, %v", status, err)
	}
	archived = false
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	status = replaceVault(t, s, "topic", 0, vaultSelection())
	if status.AccessEpoch != 1 || status.Revision != 1 {
		t.Fatalf("first approval reset archive fence: %+v", status)
	}
	id := currentVaultGrant(t, status, vault.AgentGrant, "dev").ID
	assertVaultAccess(t, s, "nod_1", "topic", id, 0, false, true)
	assertVaultAccess(t, s, "nod_1", "topic", id, 1, true, true)
}

func TestVaultStoppingPreservesAccessEpoch(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	vaultTopic(t, s, "topic")
	initial := replaceVault(t, s, "topic", 0, vaultSelection())
	id := currentVaultGrant(t, initial, vault.AgentGrant, "dev").ID
	yes, no := true, false
	for _, step := range []struct {
		patch    TopicViewPatch
		epoch    uint64
		archived bool
	}{
		{TopicViewPatch{Stopped: &yes}, 0, false},
		{TopicViewPatch{Stopped: &no}, 0, false},
		{TopicViewPatch{Archived: &yes, Stopped: &yes}, 0, false},
		{TopicViewPatch{Archived: &yes}, 1, true},
		{TopicViewPatch{Stopped: &yes}, 1, false},
		{TopicViewPatch{Stopped: &no}, 1, false},
		{TopicViewPatch{Archived: &yes}, 2, true},
		{TopicViewPatch{Stopped: &yes}, 2, false},
	} {
		if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", step.patch); err != nil {
			t.Fatal(err)
		}
		status, err := s.TopicVault(t.Context(), "topic")
		if err != nil || status.AccessEpoch != step.epoch || status.Archived != step.archived || status.Revision != initial.Revision {
			t.Fatalf("stop/archive patch = %+v, %v; want epoch %d archived %v", status, err, step.epoch, step.archived)
		}
		assertVaultAccess(t, s, "nod_1", "topic", id, step.epoch, !step.archived, !step.archived)
	}
}

func TestVaultArchiveEpochOnlyAffectsOwningSandboxTopic(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	enrolFixtureNode(t, s, "nod_other")
	vaultTopic(t, s, "topic")
	initial := replaceVault(t, s, "topic", 0, vaultSelection())
	archived := true
	for _, target := range []struct{ nodeID, topicID string }{
		{"nod_other", "topic"}, {"nod_1", "missing"},
	} {
		if _, err := s.SetTopicView(t.Context(), target.nodeID, target.topicID, TopicViewPatch{Archived: &archived}); err != nil {
			t.Fatal(err)
		}
	}
	status, err := s.TopicVault(t.Context(), "topic")
	if err != nil || !reflect.DeepEqual(initial, status) {
		t.Fatalf("another view changed the owning sandbox's epoch: %+v, %v", status, err)
	}
	var count int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_vault").Scan(&count); err != nil || count != 1 {
		t.Fatalf("non-sandbox/owner archive created vault rows: %d, %v", count, err)
	}
}

func TestVaultAccessEpochSignedRangeAndAtomicExhaustion(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	initial := replaceVault(t, s, "topic", 0, vaultSelection())
	id := currentVaultGrant(t, initial, vault.AgentGrant, "dev").ID
	if _, err := s.ResolveAgentVaultGrant(t.Context(), "nod_1", "topic", id, uint64(math.MaxInt64)+1); !errors.Is(err, ErrVaultInvalid) {
		t.Fatalf("out-of-range epoch = %v", err)
	}
	if _, err := s.writer.ExecContext(t.Context(), "UPDATE topic_vault SET access_epoch = ? WHERE topic_id = 'topic'", int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	assertVaultAccess(t, s, "nod_1", "topic", id, math.MaxInt64, true, true)
	archived := true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); !errors.Is(err, ErrVaultInvalid) {
		t.Fatalf("exhausted epoch archive = %v", err)
	}
	status, err := s.TopicVault(t.Context(), "topic")
	if err != nil || status.AccessEpoch != math.MaxInt64 || status.Archived || status.Revision != initial.Revision {
		t.Fatalf("exhausted archive did not roll back atomically: %+v, %v", status, err)
	}
	var views int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_views WHERE topic_id = 'topic'").Scan(&views); err != nil || views != 0 {
		t.Fatalf("failed archive left its view row: %d, %v", views, err)
	}
}

type vaultNetworkObservation struct {
	Generation  uint64
	OperationID string
	Incarnation string
	HostsJSON   string
	AppliedAt   string
}

func readVaultNetworkObservation(t *testing.T, s *Store, topicID string) vaultNetworkObservation {
	t.Helper()
	var observation vaultNetworkObservation
	if err := s.writer.QueryRowContext(
		t.Context(), `
		SELECT generation, operation_id, incarnation, hosts_json, applied_at
		FROM topic_vault_network_applied WHERE topic_id = ?`, topicID,
	).Scan(&observation.Generation, &observation.OperationID, &observation.Incarnation, &observation.HostsJSON, &observation.AppliedAt); err != nil {
		t.Fatal(err)
	}
	return observation
}

func TestVaultNetworkPendingTracksHostsNotIdentityOrOtherSources(t *testing.T) {
	t.Parallel()
	s, now := open(t)
	created := createSandboxTopic(t, s, "topic")
	selection := vaultSelection()
	selection.Profiles[0].Profile.Network.Allow = []string{".googleapis.com", "api.example.com:443"}
	status := replaceVault(t, s, "topic", 0, selection)
	if !status.NetworkPending {
		t.Fatal("nonempty approved hosts without an observation must be pending")
	}
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", created.Generation, created.Op.ID, "vmi_first",
		[]string{"API.EXAMPLE.COM:00443", ".GOOGLEAPIS.COM", "api.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	observed := readVaultNetworkObservation(t, s, "topic")
	if observed.Generation != created.Generation || observed.OperationID != created.Op.ID || observed.Incarnation != "vmi_first" ||
		observed.HostsJSON != `[".googleapis.com","api.example.com:443"]` || observed.AppliedAt != Stamp(*now) {
		t.Fatalf("applied observation = %+v", observed)
	}
	status, err := s.TopicVault(t.Context(), "topic")
	if err != nil || status.NetworkPending || status.Revision != 1 || status.AccessEpoch != 0 {
		t.Fatalf("matching applied policy = %+v, %v", status, err)
	}
	// Node-local overlays are their own policy source, not the vault subset.
	if err := s.RecordTopicNetworkApplied(t.Context(), "topic", protocol.TopicNetworkApplied{
		EnvironmentGeneration: created.Generation, FleetAllow: []string{},
		TopicID: "topic", Generation: int64(created.Generation), AppliedAt: *now, Allow: []string{"overlay.example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	oldID := currentVaultGrant(t, status, vault.AgentGrant, "dev").ID
	selection.Profiles[0].Profile.GCP.ServiceAccount = "another@sample-project.iam.gserviceaccount.com"
	selection.Profiles[0].Profile.GCP.DefaultProject = "another-project"
	selection.Profiles[0].Profile.GCP.Create = true
	selection.Profiles[0].Profile.Terraform.Output = "changed.tf"
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if status.NetworkPending || currentVaultGrant(t, status, vault.AgentGrant, "dev").ID == oldID {
		t.Fatalf("identity-only edit changed pending network state: %+v", status)
	}
	selection.Profiles[0].Profile.Network.Allow = []string{"changed.example.com"}
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if !status.NetworkPending || readVaultNetworkObservation(t, s, "topic") != observed {
		t.Fatalf("changed hosts were claimed applied: %+v", status)
	}
}

func TestVaultNetworkDesiredSetUsesEnabledAgentUnion(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	created := createSandboxTopic(t, s, "topic")
	selection := vaultSelection()
	selection.Profiles[0].Profile.Network.Allow = []string{"shared.example.com"}
	second := selection.Profiles[0]
	second.Name = "prod"
	selection.Profiles = append(selection.Profiles, second)
	status := replaceVault(t, s, "topic", 0, selection)
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", created.Generation, created.Op.ID, "vmi_first", []string{"shared.example.com"}); err != nil {
		t.Fatal(err)
	}
	withdrawnOne := selection
	withdrawnOne.Profiles = selection.Profiles[1:]
	status = replaceVault(t, s, "topic", status.Revision, withdrawnOne)
	if status.NetworkPending {
		t.Fatal("withdrawing one source of a shared host made the unchanged union pending")
	}
	selection.Enabled = false
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if !status.NetworkPending {
		t.Fatal("master disable concealed the still-applied vault contribution")
	}
	selection.Enabled = true
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if status.NetworkPending {
		t.Fatal("reenable of unchanged applied hosts remained pending")
	}
	archived := true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	status, err := s.TopicVault(t.Context(), "topic")
	if err != nil || status.NetworkPending {
		t.Fatalf("archive changed desired network policy: %+v, %v", status, err)
	}
	selection.Profiles = nil
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if !status.NetworkPending {
		t.Fatal("removing all agent hosts concealed the still-applied contribution")
	}
	// A build mapping contributes no agent egress rules, even on a fresh topic.
	createSandboxTopic(t, s, "build-only")
	status = replaceVault(t, s, "build-only", 0, selection)
	if status.NetworkPending {
		t.Fatal("build registry host was included in desired agent network policy")
	}
}

func TestVaultNetworkReportsFenceGenerationOperationAndIncarnation(t *testing.T) {
	t.Parallel()
	s, now := open(t)
	created := createSandboxTopic(t, s, "topic")
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", created.Generation, created.Op.ID, "vmi_first", []string{"old.example.com"}); err != nil {
		t.Fatal(err)
	}
	ready := makeReady(t, s, "topic", created.Op.ID)
	restart, err := s.IntendLifecycle(t.Context(), "topic", lifecycle.KindRestart, "op_restart", ready.Revision)
	if err != nil || restart.Generation != created.Generation {
		t.Fatalf("same-generation restart precondition: %+v, %v", restart, err)
	}
	hosts := []string{"current.example.com"}
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", restart.Generation, restart.Op.ID, "vmi_current", hosts); err != nil {
		t.Fatal(err)
	}
	current := readVaultNetworkObservation(t, s, "topic")
	*now = now.Add(time.Second)
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", restart.Generation, restart.Op.ID, "vmi_current", []string{"CURRENT.EXAMPLE.COM", "current.example.com"}); err != nil {
		t.Fatal(err)
	}
	for _, report := range []struct {
		generation  uint64
		operationID string
		incarnation string
		hosts       []string
	}{
		{created.Generation, created.Op.ID, "vmi_first", []string{"old.example.com"}},
		{restart.Generation - 1, restart.Op.ID, "vmi_current", hosts},
		{restart.Generation + 1, restart.Op.ID, "vmi_current", hosts},
		{restart.Generation, restart.Op.ID, "vmi_different", hosts},
		{restart.Generation, restart.Op.ID, "vmi_current", []string{"unverified.example.com"}},
	} {
		if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", report.generation, report.operationID, report.incarnation, report.hosts); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("stale/conflicting observation %+v = %v", report, err)
		}
		if got := readVaultNetworkObservation(t, s, "topic"); got != current {
			t.Fatalf("rejected report or duplicate replaced evidence: %+v -> %+v", current, got)
		}
	}
	ready = makeReady(t, s, "topic", restart.Op.ID)
	recreate, err := s.IntendLifecycle(t.Context(), "topic", lifecycle.KindRecreate, "op_recreate", ready.Revision)
	if err != nil || recreate.Generation != restart.Generation+1 {
		t.Fatalf("new generation precondition: %+v, %v", recreate, err)
	}
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", restart.Generation, recreate.Op.ID, "vmi_new", nil); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("current operation with old generation = %v", err)
	}
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", recreate.Generation, recreate.Op.ID, "vmi_new", nil); err != nil {
		t.Fatal(err)
	}
	if got := readVaultNetworkObservation(t, s, "topic"); got.Generation != recreate.Generation || got.HostsJSON != "[]" {
		t.Fatalf("new generation empty contribution = %+v", got)
	}
}

func TestVaultNetworkReportRequiresOwnerSandboxAndVerifiedOperation(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	created := createSandboxTopic(t, s, "topic")
	createTopicRow(t, s, Topic{ID: "no-lifecycle", NodeID: "nod_1", ProjectID: testProject(t, s, "owner/vault")})
	for _, report := range []struct {
		nodeID, topicID, operationID string
	}{
		{"nod_other", "topic", created.Op.ID},
		{"nod_1", "no-lifecycle", "op_unknown"},
		{"nod_1", "missing", created.Op.ID},
	} {
		if err := s.RecordVaultNetworkApplied(t.Context(), report.nodeID, report.topicID, created.Generation, report.operationID, "vmi_first", nil); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("unauthorized observation %+v = %v", report, err)
		}
	}
	for _, report := range []struct {
		generation  uint64
		operationID string
		incarnation string
		hosts       []string
	}{
		{created.Generation, "", "vmi_reattached", []string{"changed.example.com"}},
		{created.Generation, created.Op.ID, "", nil},
		{uint64(math.MaxInt64) + 1, created.Op.ID, "vmi_first", nil},
		{created.Generation, created.Op.ID, "vmi_first", []string{"public"}},
	} {
		if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", report.generation, report.operationID, report.incarnation, report.hosts); !errors.Is(err, ErrVaultInvalid) {
			t.Fatalf("invalid observation %+v = %v", report, err)
		}
	}
	var count int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_vault_network_applied").Scan(&count); err != nil || count != 0 {
		t.Fatalf("rejected reports wrote observations: %d, %v", count, err)
	}
}

func TestVaultNetworkObservationPersistsAndCascades(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	created := createSandboxTopic(t, s, "topic")
	selection := vaultSelection()
	status := replaceVault(t, s, "topic", 0, selection)
	if err := s.RecordVaultNetworkApplied(t.Context(), "nod_1", "topic", created.Generation, created.Op.ID, "vmi_first", selection.Profiles[0].Profile.Network.Allow); err != nil {
		t.Fatal(err)
	}
	before := readVaultNetworkObservation(t, s, "topic")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path)
	if got := readVaultNetworkObservation(t, s, "topic"); got != before {
		t.Fatalf("reopen changed applied observation: %+v", got)
	}
	got, err := s.TopicVault(t.Context(), "topic")
	if err != nil || got.NetworkPending || got.Revision != status.Revision {
		t.Fatalf("reopened pending state = %+v, %v", got, err)
	}
	if deleted, err := s.ForgetTopic(t.Context(), "topic", "nod_1"); err != nil || !deleted {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	var count int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM topic_vault_network_applied").Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted topic retained network observation: %d, %v", count, err)
	}
}

func TestVaultBuildFinalizationCommitsCurrentAcceptedOrRunningIssuance(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{false, true} {
		s, now := open(t)
		created := createSandboxTopic(t, s, "topic")
		selection := vaultSelection()
		selection.Enabled = false // Build issuance is independent of agent auth.
		status := replaceVault(t, s, "topic", 0, selection)
		grant, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", "us-docker.pkg.dev")
		if err != nil {
			t.Fatal(err)
		}
		if running {
			if _, err := s.ApplyLifecycleProgress(t.Context(), "topic", lifecycle.Progress{
				OperationID: created.Op.ID, Generation: created.Generation, Daemon: "d1", Seq: 1, Status: lifecycle.StatusRunning,
			}, "d1"); err != nil {
				t.Fatal(err)
			}
		}
		expiry := now.Add(time.Hour + time.Nanosecond)
		if err := s.FinalizeVaultBuildIssuance(t.Context(), "nod_1", "topic", created.Op.ID, grant.ID, expiry); err != nil {
			t.Fatalf("finalize current operation (running=%v): %v", running, err)
		}
		// The finalizer has committed and released its transaction. A lifecycle
		// completion afterwards proceeds normally; it does not undo that issuance.
		completed := makeReady(t, s, "topic", created.Op.ID)
		if completed.Op.Status != lifecycle.StatusSucceeded {
			t.Fatalf("post-issuance completion = %+v", completed)
		}
		got, err := s.TopicVault(t.Context(), "topic")
		if err != nil || got.Revision != status.Revision || got.AccessEpoch != status.AccessEpoch {
			t.Fatalf("finalization changed approval counters: %+v, %v", got, err)
		}
		if evidence := currentVaultGrant(t, got, vault.BuildGrant, "us-docker.pkg.dev"); evidence.IssuedUntil != Stamp(now.Add(time.Hour+time.Millisecond)) {
			t.Fatalf("committed expiry evidence = %+v", evidence)
		}
	}
}

func TestVaultBuildFinalizationDeniesStaleOperationButCommitsExpiry(t *testing.T) {
	t.Parallel()
	for _, transition := range []string{"failed", "completed", "replaced", "archived"} {
		t.Run(transition, func(t *testing.T) {
			s, now := open(t)
			created := createSandboxTopic(t, s, "topic")
			replaceVault(t, s, "topic", 0, vaultSelection())
			grant, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", "us-docker.pkg.dev")
			if err != nil {
				t.Fatal(err)
			}
			// The initial grant and operation were usable. These real lifecycle
			// writes represent events while Google's mint request was in flight.
			switch transition {
			case "failed":
				failed, err := s.AbandonLifecycleOperation(t.Context(), "topic", created.Op.ID, lifecycle.Failure{
					Category: lifecycle.FailureInfrastructure, Code: "preparation_failed", Message: "preparation failed during mint",
				})
				if err != nil || failed.Op.Status != lifecycle.StatusFailed {
					t.Fatalf("failure precondition = %+v, %v", failed, err)
				}
			case "completed":
				makeReady(t, s, "topic", created.Op.ID)
			case "replaced":
				ready := makeReady(t, s, "topic", created.Op.ID)
				restarted, err := s.IntendLifecycle(t.Context(), "topic", lifecycle.KindRestart, "op_new", ready.Revision)
				if err != nil || restarted.Generation != created.Generation || restarted.Op.ID == created.Op.ID || restarted.Op.Status != lifecycle.StatusAccepted {
					t.Fatalf("same-generation replacement precondition = %+v, %v", restarted, err)
				}
			case "archived":
				enrolFixtureNode(t, s, "nod_1")
				archived := true
				if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
					t.Fatal(err)
				}
			}
			expiry := now.Add(time.Hour)
			if err := s.FinalizeVaultBuildIssuance(t.Context(), "nod_1", "topic", created.Op.ID, grant.ID, expiry); !errors.Is(err, ErrVaultDenied) {
				t.Fatalf("stale finalization = %v", err)
			}
			status, err := s.TopicVault(t.Context(), "topic")
			if err != nil {
				t.Fatal(err)
			}
			if evidence := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev"); evidence.IssuedUntil != Stamp(expiry) {
				t.Fatalf("stale issuance lost expiry evidence: %+v", evidence)
			}
		})
	}
}

func TestVaultBuildFinalizationRejectsRetiredGrantAndRetainsEvidence(t *testing.T) {
	t.Parallel()
	s, now := open(t)
	created := createSandboxTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	grant := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev")
	if err := s.RecordVaultIssuedExpiry(t.Context(), "topic", grant.ID, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	replaceVault(t, s, "topic", status.Revision, vault.Selection{})
	expiry := now.Add(time.Hour)
	if err := s.FinalizeVaultBuildIssuance(t.Context(), "nod_1", "topic", created.Op.ID, grant.ID, expiry); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("retired grant finalization = %v", err)
	}
	status, err := s.TopicVault(t.Context(), "topic")
	if err != nil || len(status.Grants) != 1 || !status.Grants[0].Retired || status.Grants[0].IssuedUntil != Stamp(expiry) {
		t.Fatalf("retired finalization evidence = %+v, %v", status, err)
	}
}

func TestVaultBuildFinalizationOwnershipDenialDoesNotWriteAnotherTopicsEvidence(t *testing.T) {
	t.Parallel()
	s, now := open(t)
	created := createSandboxTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	grant := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev")
	createSandboxTopic(t, s, "other-topic")
	for _, target := range []struct{ nodeID, topicID, grantID string }{
		{"nod_other", "topic", grant.ID},
		{"nod_1", "other-topic", grant.ID},
		{"nod_1", "missing", grant.ID},
		{"nod_1", "topic", "missing-grant"},
	} {
		if err := s.FinalizeVaultBuildIssuance(t.Context(), target.nodeID, target.topicID, created.Op.ID, target.grantID, now.Add(time.Hour)); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("ownership/missing grant finalization %+v = %v", target, err)
		}
	}
	got, err := s.TopicVault(t.Context(), "topic")
	if err != nil || !reflect.DeepEqual(status, got) {
		t.Fatalf("unowned finalization changed evidence: %+v, %v", got, err)
	}
	// An agent grant cannot be delivered as a build credential, even on the
	// correct topic and operation. Its actual minted expiry is still evidence.
	agent := currentVaultGrant(t, status, vault.AgentGrant, "dev")
	if err := s.FinalizeVaultBuildIssuance(t.Context(), "nod_1", "topic", created.Op.ID, agent.ID, now.Add(time.Hour)); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("agent grant used for build issuance = %v", err)
	}
	got, err = s.TopicVault(t.Context(), "topic")
	if err != nil || currentVaultGrant(t, got, vault.AgentGrant, "dev").IssuedUntil != Stamp(now.Add(time.Hour)) {
		t.Fatalf("wrong-kind actual expiry was lost: %+v, %v", got, err)
	}
}

func TestVaultBuildFinalizationExpiryWriteFailureNeverAuthorizesDelivery(t *testing.T) {
	t.Parallel()
	s, now := open(t)
	created := createSandboxTopic(t, s, "topic")
	status := replaceVault(t, s, "topic", 0, vaultSelection())
	grant := currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev")
	if _, err := s.writer.ExecContext(t.Context(), `
		CREATE TRIGGER reject_issued_expiry BEFORE UPDATE OF issued_until ON topic_vault_grants
		BEGIN SELECT RAISE(ABORT, 'expiry evidence write rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeVaultBuildIssuance(t.Context(), "nod_1", "topic", created.Op.ID, grant.ID, now.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "expiry evidence write rejected") {
		t.Fatalf("expiry write failure = %v", err)
	}
	got, err := s.TopicVault(t.Context(), "topic")
	if err != nil || !reflect.DeepEqual(status, got) {
		t.Fatalf("failed expiry write changed evidence: %+v, %v", got, err)
	}
}

func vaultSecret() vault.SecretSelection {
	return vault.SecretSelection{
		Name:  "NPM_TOKEN",
		GCP:   vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
		Hosts: []string{"europe-npm.pkg.dev:443"},
	}
}

// A minted secret is pinned like any other approval: the runtime snapshot is
// stored, an equivalent replacement keeps its ID, and changing the identity or
// the destinations retires the old grant instead of retargeting it.
func TestVaultSecretGrantsArePinnedRetainedAndRetired(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	selection := vaultSelection()
	selection.Secrets = []vault.SecretSelection{vaultSecret()}
	status := replaceVault(t, s, "topic", 0, selection)
	secret := currentVaultGrant(t, status, vault.SecretGrant, "NPM_TOKEN")
	want := vault.Grant{
		ID: secret.ID, Kind: vault.SecretGrant, Name: "NPM_TOKEN",
		GCP:     vault.GCPIdentity{ServiceAccount: "minter@sample-project.iam.gserviceaccount.com"},
		Network: vault.Network{Allow: []string{"europe-npm.pkg.dev:443"}},
	}
	if !reflect.DeepEqual(secret, want) {
		t.Fatalf("secret grant = %+v, want %+v", secret, want)
	}

	// The minted value's destinations are the project's own, already in the
	// sandbox policy, so they are no vault network contribution.
	if status.NetworkPending != anyAgentHosts(status) {
		t.Errorf("secret hosts changed the pending network contribution: %+v", status)
	}

	// A provisioning-only change is the same runtime approval.
	selection.Secrets[0].GCP.Create = true
	selection.Secrets[0].GCP.Bindings = []vault.IAMBinding{{Role: "roles/viewer", Project: "sample-project"}}
	status = replaceVault(t, s, "topic", status.Revision, selection)
	if got := currentVaultGrant(t, status, vault.SecretGrant, "NPM_TOKEN"); !reflect.DeepEqual(got, want) {
		t.Fatalf("provisioning change altered the secret grant: %+v", got)
	}

	// A different account for the same name is a different approval.
	selection.Secrets[0].GCP.ServiceAccount = "another@sample-project.iam.gserviceaccount.com"
	status = replaceVault(t, s, "topic", status.Revision, selection)
	replaced := currentVaultGrant(t, status, vault.SecretGrant, "NPM_TOKEN")
	if replaced.ID == secret.ID {
		t.Errorf("a new minting identity kept grant %s", secret.ID)
	}

	// Withdrawing it leaves nothing current, and nothing minted evidence to keep.
	selection.Secrets = nil
	status = replaceVault(t, s, "topic", status.Revision, selection)
	for _, grant := range status.Grants {
		if grant.Kind == vault.SecretGrant {
			t.Errorf("withdrawn secret grant still present: %+v", grant)
		}
	}
	// The other kinds are untouched by a secret edit.
	currentVaultGrant(t, status, vault.AgentGrant, "dev")
	currentVaultGrant(t, status, vault.BuildGrant, "us-docker.pkg.dev")
}

// anyAgentHosts says whether this approval has an agent contribution at all, so
// the secret test asserts against the agent-only rule rather than a constant.
func anyAgentHosts(status vault.Status) bool {
	for _, grant := range status.Grants {
		if grant.Kind == vault.AgentGrant && !grant.Retired && len(grant.Network.Allow) > 0 {
			return true
		}
	}
	return false
}

// A grant the guest can reach is not the same approval as one only the node can
// use, so withdrawing the guest's reach retires it rather than narrowing a grant
// the guest already holds a token from.
func TestVaultGuestReachIsPartOfTheApprovedIdentity(t *testing.T) {
	t.Parallel()
	node := vault.Grant{Kind: vault.BuildGrant, Host: "us-docker.pkg.dev"}
	guest := node
	guest.Guest = true
	if node.SameIdentity(guest) {
		t.Error("a guest-reachable mapping matched a node-only one")
	}
	if !guest.SameIdentity(guest) {
		t.Error("a guest-reachable mapping did not match itself")
	}
}

// An ad-hoc topic takes no minting approval on creation.
func TestVaultSecretsRequireAProjectTopic(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	selection := vault.Selection{Secrets: []vault.SecretSelection{vaultSecret()}}
	_, err := createTestTopic(t.Context(), s, Topic{ID: "adhoc", NodeID: "nod_1", Vault: selection})
	if !errors.Is(err, ErrVaultInvalid) {
		t.Errorf("creation with an ad-hoc topic's secret = %v, want ErrVaultInvalid", err)
	}
}

// Docker Hub under any of its names is one approval: the mapping is stored
// under docker.io however it was written, and a grant an operator approved
// before the names collapsed still resolves for the host a pull asks for.
func TestVaultBuildGrantsCollapseDockerHubNames(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	vaultTopic(t, s, "topic")
	names := []string{"docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com"}
	selection := vaultSelection()
	selection.Registries[0].Host = "index.docker.io"
	selection.Registries[0].Guest = true
	status := replaceVault(t, s, "topic", 0, selection)
	stored := currentVaultGrant(t, status, vault.BuildGrant, "docker.io")
	if stored.Host != "docker.io" {
		t.Fatalf("stored host = %q, want docker.io", stored.Host)
	}
	for _, asked := range names {
		if _, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", asked); err != nil {
			t.Errorf("build grant for %s: %v", asked, err)
		}
		if _, err := s.ResolveGuestRegistryVaultGrant(t.Context(), "nod_1", "topic", asked, 0); err != nil {
			t.Errorf("guest grant for %s: %v", asked, err)
		}
	}
	// A row written before the names collapsed keeps its spelling, and no
	// migration rewrites it — the read has to accept it.
	if _, err := s.writer.ExecContext(
		t.Context(),
		"UPDATE topic_vault_grants SET host = ? WHERE kind = 'build' AND retired = 0", "registry.hub.docker.com",
	); err != nil {
		t.Fatal(err)
	}
	for _, asked := range names {
		if _, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", asked); err != nil {
			t.Errorf("legacy row for %s: %v", asked, err)
		}
		if _, err := s.ResolveGuestRegistryVaultGrant(t.Context(), "nod_1", "topic", asked, 0); err != nil {
			t.Errorf("legacy guest row for %s: %v", asked, err)
		}
	}
	if _, err := s.ResolveBuildVaultGrant(t.Context(), "nod_1", "topic", "us-docker.pkg.dev"); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("another registry resolved: %v", err)
	}
}
