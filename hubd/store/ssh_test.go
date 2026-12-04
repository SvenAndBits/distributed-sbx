package store

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func sshTestMaterial(t *testing.T) []byte {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "private-comment-sentinel")
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func importSSH(t *testing.T, s *Store, revision uint64, material []byte) sshkeys.Snapshot {
	t.Helper()
	snapshot, err := s.ImportSSHKey(t.Context(), revision, "test identity", material, nil)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func applySSH(t *testing.T, s *Store, topicID, bootID string) sshkeys.Binding {
	t.Helper()
	state, err := s.TopicSSHState(t.Context(), topicID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Pending == nil {
		t.Fatal("no pending application")
	}
	binding := state.Pending.Binding
	binding.BootID = bootID
	if _, err := s.AcknowledgeTopicSSH(t.Context(), "nod_1", topicID, binding); err != nil {
		t.Fatal(err)
	}
	return binding
}

func TestSSHCollectionEncryptionSelectionsAndRevision(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	initial, err := s.SSHSettings(ctx)
	if err != nil || initial.Revision != 0 || len(initial.Keys) != 0 || initial.SigningKeyID != "" || !strings.Contains(initial.KnownHosts, "github.com") {
		t.Fatalf("fresh settings: %+v %v", initial, err)
	}
	material := sshTestMaterial(t)
	first := importSSH(t, s, 0, material)
	key := first.Keys[0]
	if first.AuthenticationKeyID != "" || first.SigningKeyID != "" || first.CommitterEmail != "" {
		t.Fatal("import selected identity")
	}
	var sealed string
	if err := s.writer.QueryRowContext(ctx, "SELECT private_key FROM ssh_keys WHERE id = ?", key.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "PRIVATE KEY") || sealed == string(material) {
		t.Fatal("plaintext database column")
	}
	opened, present, err := s.decryptSecret(sealed)
	if err != nil || !present {
		t.Fatalf("encrypted key cannot open: %v", err)
	}
	if _, err := ssh.ParsePrivateKey([]byte(opened)); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("PRIVATE KEY")) || bytes.Contains(encoded, []byte(sealed)) {
		t.Fatal("public snapshot leaked private material")
	}
	if _, err := s.ImportSSHKey(ctx, first.Revision, "duplicate", material, nil); !errors.Is(err, ErrSSHDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.UpdateSSHSettings(ctx, 0, sshkeys.Settings{}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale write: %v", err)
	}
	selected, err := s.UpdateSSHSettings(ctx, first.Revision, sshkeys.Settings{AuthenticationKeyID: key.ID, SigningKeyID: key.ID, CommitterName: "Explicit Person", CommitterEmail: "person@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteSSHKey(ctx, selected.Revision, key.ID); !errors.Is(err, ErrSSHKeySelected) {
		t.Fatalf("selected delete: %v", err)
	}
	selected.SigningKeyID, selected.CommitterName, selected.CommitterEmail = "", "", ""
	authOnly, err := s.UpdateSSHSettings(ctx, selected.Revision, selected.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteSSHKey(ctx, authOnly.Revision, key.ID); !errors.Is(err, ErrSSHKeySelected) {
		t.Fatalf("authentication delete: %v", err)
	}
	cleared, err := s.UpdateSSHSettings(ctx, authOnly.Revision, sshkeys.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := s.DeleteSSHKey(ctx, cleared.Revision, key.ID)
	if err != nil || len(deleted.Keys) != 0 {
		t.Fatalf("delete: %v", err)
	}
	reimported := importSSH(t, s, deleted.Revision, material)
	if reimported.Keys[0].ID == key.ID || reimported.Keys[0].Fingerprint != key.Fingerprint {
		t.Fatal("reimport identity not fresh")
	}
}

func TestSSHLiveRevocationAndSnapshotIsolation(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	material := sshTestMaterial(t)
	first := importSSH(t, s, 0, material)
	createSandboxTopic(t, s, "topic")
	binding := applySSH(t, s, "topic", "boot-1")
	second := importSSH(t, s, first.Revision, sshTestMaterial(t))
	identities, err := s.TopicSSHIdentities(ctx, "nod_1", "topic", binding)
	if err != nil || len(identities) != 1 || identities[0].ID != first.Keys[0].ID {
		t.Fatalf("pinned identities: %+v %v", identities, err)
	}
	data := []byte("sign during preparation before clone")
	signature, err := s.SignTopicSSH(ctx, "nod_1", "topic", binding, first.Keys[0].ID, data, 0)
	if err != nil {
		t.Fatal(err)
	}
	public, err := sshkeys.PublicKey(first.Keys[0].PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := public.Verify(data, signature); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.DeleteSSHKey(ctx, second.Revision, first.Keys[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	reimported := importSSH(t, s, deleted.Revision, material)
	if len(reimported.Keys) != 2 {
		t.Fatal("unexpected collection")
	}
	identities, err = s.TopicSSHIdentities(ctx, "nod_1", "topic", binding)
	if err != nil || len(identities) != 0 {
		t.Fatalf("deleted/reimported identity reactivated: %+v %v", identities, err)
	}
	if _, err := s.SignTopicSSH(ctx, "nod_1", "topic", binding, first.Keys[0].ID, data, 0); !errors.Is(err, ErrSSHKeyNotFound) {
		t.Fatalf("deleted signing key: %v", err)
	}
	state, err := s.TopicSSHState(ctx, "topic")
	if err != nil || state.Applied.Snapshot.Revision != first.Revision || len(state.Applied.Snapshot.Keys) != 1 {
		t.Fatalf("applied snapshot changed: %+v %v", state, err)
	}
	ready := makeReady(t, s, "topic", "op_1")
	if _, err := s.IntendLifecycle(ctx, "topic", lifecycle.KindRestart, "restart", ready.Revision); err != nil {
		t.Fatal(err)
	}
	state, err = s.TopicSSHState(ctx, "topic")
	if err != nil {
		t.Fatal(err)
	}
	if state.Pending.Snapshot.Revision != reimported.Revision || state.Epoch <= binding.Epoch {
		t.Fatal("restart did not atomically capture latest snapshot")
	}
	if _, err := s.TopicSSHIdentities(ctx, "nod_1", "topic", binding); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("old boot after restart: %v", err)
	}
}

func TestRelayMaintenancePreservesOnlyTheAppliedSSHBoot(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	keys := importSSH(t, s, 0, sshTestMaterial(t))
	createSandboxTopic(t, s, "topic")
	binding := applySSH(t, s, "topic", "boot-1")
	ready := makeReady(t, s, "topic", "op_1")
	check := func() {
		t.Helper()
		identities, err := s.TopicSSHIdentities(ctx, "nod_1", "topic", binding)
		if err != nil || len(identities) != 1 || identities[0].ID != keys.Keys[0].ID {
			t.Fatalf("maintenance revoked applied SSH: %+v, %v", identities, err)
		}
		wrong := binding
		wrong.BootID = "another-boot"
		if _, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", wrong); !errors.Is(err, ErrSSHBinding) {
			t.Fatalf("maintenance acquired another boot: %v", err)
		}
	}
	for _, status := range []lifecycle.Status{lifecycle.StatusFailed, lifecycle.StatusSucceeded} {
		accepted, err := s.IntendLifecycle(ctx, "topic", lifecycle.KindRearmRelay, "relay_"+string(status), ready.Revision)
		if err != nil {
			t.Fatal(err)
		}
		check()
		report := lifecycle.Progress{OperationID: accepted.Op.ID, Generation: 1, Daemon: "d1", Seq: 1, Status: status}
		if status == lifecycle.StatusFailed {
			report.Retained = lifecycle.StateReady
			report.Failure = &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Code: "relay_proxy_down"}
		}
		ready, err = s.ApplyLifecycleProgress(ctx, "topic", report, "d1")
		if err != nil {
			t.Fatal(err)
		}
		check()
	}
	if _, err := s.IntendLifecycle(ctx, "topic", lifecycle.KindRestart, "restart", ready.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopicSSHIdentities(ctx, "nod_1", "topic", binding); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("restart retained old SSH authority: %v", err)
	}
}

func TestSSHAcknowledgmentFencesAndReopen(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	enrolFixtureNode(t, s, "nod_1")
	ctx := t.Context()
	first := importSSH(t, s, 0, sshTestMaterial(t))
	createSandboxTopic(t, s, "topic")
	state, err := s.TopicSSHState(ctx, "topic")
	if err != nil {
		t.Fatal(err)
	}
	binding := state.Pending.Binding
	if _, err := s.TopicSSHIdentities(ctx, "nod_1", "topic", binding); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("pending identities: %v", err)
	}
	binding.BootID = "boot-1"
	for _, change := range []func(*sshkeys.Binding){
		func(b *sshkeys.Binding) { b.Generation++ }, func(b *sshkeys.Binding) { b.Epoch++ },
		func(b *sshkeys.Binding) { b.Revision++ }, func(b *sshkeys.Binding) { b.OperationID = "other" },
	} {
		wrong := binding
		change(&wrong)
		if _, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", wrong); !errors.Is(err, ErrSSHBinding) {
			t.Fatalf("wrong binding: %v", err)
		}
	}
	if _, err := s.AcknowledgeTopicSSH(ctx, "other-node", "topic", binding); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("wrong owner: %v", err)
	}
	app, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", binding)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", binding); err != nil || !reflect.DeepEqual(app, duplicate) {
		t.Fatalf("idempotent acknowledgment: %v", err)
	}
	wrongBoot := binding
	wrongBoot.BootID = "other-boot"
	if _, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", wrongBoot); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("new boot without operation: %v", err)
	}
	makeReady(t, s, "topic", "op_1")
	importSSH(t, s, first.Revision, sshTestMaterial(t))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openAt(t, path)
	identities, err := reopened.TopicSSHIdentities(ctx, "nod_1", "topic", binding)
	if err != nil || len(identities) != 1 {
		t.Fatalf("reopen changed application: %+v %v", identities, err)
	}
	archived := true
	if _, err := reopened.SetTopicView(ctx, "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	archived = false
	if _, err := reopened.SetTopicView(ctx, "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.TopicSSHIdentities(ctx, "nod_1", "topic", binding); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("missed archive/unarchive revived binding: %v", err)
	}
	if _, err := reopened.AcknowledgeTopicSSH(ctx, "nod_1", "topic", binding); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("old boot acquired upgraded epoch: %v", err)
	}
}

func TestSSHFailedRestartNeverReactivatesRetainedBinding(t *testing.T) {
	t.Parallel()
	for _, appliedBeforeFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "before replacement", true: "after application"}[appliedBeforeFailure], func(t *testing.T) {
			path := freshDatabase(t)
			s := openAt(t, path)
			ctx := t.Context()
			importSSH(t, s, 0, sshTestMaterial(t))
			createSandboxTopic(t, s, "topic")
			old := applySSH(t, s, "topic", "boot-old")
			ready := makeReady(t, s, "topic", "op_1")
			if _, err := s.IntendLifecycle(ctx, "topic", lifecycle.KindRestart, "restart", ready.Revision); err != nil {
				t.Fatal(err)
			}
			state, err := s.TopicSSHState(ctx, "topic")
			if err != nil {
				t.Fatal(err)
			}
			pending := state.Pending.Binding
			pending.BootID = "boot-new"
			if appliedBeforeFailure {
				if _, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", pending); err != nil {
					t.Fatal(err)
				}
			}
			failed, err := s.ApplyLifecycleProgress(ctx, "topic", lifecycle.Progress{
				OperationID: "restart", Generation: old.Generation, Daemon: "d1", Seq: 1, Status: lifecycle.StatusFailed,
				Retained: lifecycle.StateReady, Failure: &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Code: "setup_failed", Message: "setup failed"},
			}, "d1")
			if err != nil {
				t.Fatal(err)
			}
			if failed.State != lifecycle.StateReady {
				t.Fatal("test requires retained readiness")
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openAt(t, path)
			for _, b := range []sshkeys.Binding{old, pending} {
				if _, err := s.TopicSSHIdentities(ctx, "nod_1", "topic", b); !errors.Is(err, ErrSSHBinding) {
					t.Fatalf("failed binding revived after restart: %v", err)
				}
				if _, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", b); !errors.Is(err, ErrSSHBinding) {
					t.Fatalf("failed acknowledgment revived: %v", err)
				}
			}
			state, err = s.TopicSSHState(ctx, "topic")
			if err != nil || state.Pending != nil || state.Applied == nil || state.Epoch <= state.Applied.Binding.Epoch {
				t.Fatalf("retired state: %+v %v", state, err)
			}
		})
	}
}

func TestSSHCorruptionUnavailableAndUnconfiguredAreDistinct(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	ctx := t.Context()
	first := importSSH(t, s, 0, sshTestMaterial(t))
	second := importSSH(t, s, first.Revision, sshTestMaterial(t))
	createSandboxTopic(t, s, "topic")
	binding := applySSH(t, s, "topic", "boot")
	keyID := first.Keys[0].ID
	noCipher, err := openTest(ctx, path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = noCipher.Close() })
	if _, err := noCipher.SSHSettings(ctx); err != nil {
		t.Fatalf("metadata needs encryption key: %v", err)
	}
	if _, err := noCipher.SignTopicSSH(ctx, "nod_1", "topic", binding, keyID, []byte("data"), 0); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("unavailable: %v", err)
	}
	if _, err := noCipher.ImportSSHKey(ctx, second.Revision, "new", sshTestMaterial(t), nil); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("unavailable import: %v", err)
	}
	if _, err := s.TopicSSHState(ctx, "missing"); !errors.Is(err, ErrSSHStateMissing) {
		t.Fatalf("missing state: %v", err)
	}
	var replacement string
	if err := s.writer.QueryRowContext(ctx, "SELECT private_key FROM ssh_keys WHERE id != ?", keyID).Scan(&replacement); err != nil {
		t.Fatal(err)
	}
	for _, corrupt := range []string{"not ciphertext", replacement} {
		if _, err := s.writer.ExecContext(ctx, "UPDATE ssh_keys SET private_key = ? WHERE id = ?", corrupt, keyID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SSHSettings(ctx); err != nil {
			t.Fatalf("metadata decrypted a corrupt secret: %v", err)
		}
		if _, err := s.SignTopicSSH(ctx, "nod_1", "topic", binding, keyID, []byte("data"), 0); !errors.Is(err, ErrSSHCorrupt) {
			t.Fatalf("corrupt key accepted: %v", err)
		}
	}
	if _, err := s.writer.ExecContext(ctx, "UPDATE topic_ssh SET applied_json = '{}' WHERE topic_id = 'topic'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopicSSHState(ctx, "topic"); !errors.Is(err, ErrSSHCorrupt) {
		t.Fatalf("malformed snapshot: %v", err)
	}
}

func TestSSHConcurrentSettingsAndLifecycleCaptureUseOneRevision(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	first := importSSH(t, s, 0, sshTestMaterial(t))
	const writers = 8
	start := make(chan struct{})
	results := make(chan error, writers)
	for range writers {
		go func() {
			<-start
			_, err := s.UpdateSSHSettings(ctx, first.Revision, sshkeys.Settings{AuthenticationKeyID: first.Keys[0].ID})
			results <- err
		}()
	}
	close(start)
	succeeded := 0
	for range writers {
		err := <-results
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrStaleRevision) {
			t.Fatal(err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("%d concurrent writes won", succeeded)
	}
	before, err := s.SSHSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start = make(chan struct{})
	created := make(chan error, 1)
	updated := make(chan error, 1)
	projectID := testProject(t, s, "acme/api")
	go func() {
		<-start
		_, err := s.CreateTopicLifecycle(ctx, Topic{ID: "topic", NodeID: "nod_1", Name: "api", ProjectID: projectID, Repo: "acme/api", Dir: "/work/api"}, "op", ExecutionProfile{})
		created <- err
	}()
	go func() {
		<-start
		_, err := s.UpdateSSHSettings(ctx, before.Revision, sshkeys.Settings{})
		updated <- err
	}()
	close(start)
	if err := <-created; err != nil {
		t.Fatal(err)
	}
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
	after, err := s.SSHSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state, err := s.TopicSSHState(ctx, "topic")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(state.Pending.Snapshot, before) && !reflect.DeepEqual(state.Pending.Snapshot, after) {
		t.Fatalf("torn snapshot: %+v", state.Pending.Snapshot)
	}
}

func TestSSHConcurrentWritersAcrossSQLiteConnections(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	first, second := openAt(t, path), openAt(t, path)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, s := range []*Store{first, second} {
		go func() {
			<-start
			_, err := s.UpdateSSHSettings(t.Context(), 0, sshkeys.Settings{})
			results <- err
		}()
	}
	close(start)
	a, b := <-results, <-results
	switch {
	case a == nil && errors.Is(b, ErrStaleRevision), b == nil && errors.Is(a, ErrStaleRevision):
	default:
		t.Fatalf("concurrent database connections: %v / %v", a, b)
	}
}

func TestSSHCreationRetryAndHostPlacement(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	topic := Topic{ID: "topic", NodeID: "nod_1", Name: "api", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api", CreateRequestID: "request"}
	if _, err := s.CreateTopicLifecycle(ctx, topic, "op", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	before, err := s.TopicSSHState(ctx, topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	importSSH(t, s, 0, sshTestMaterial(t))
	topic.ID = "retry-id"
	if _, err := s.CreateTopicLifecycle(ctx, topic, "retry-op", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	after, err := s.TopicSSHState(ctx, "topic")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("creation retry recaptured SSH: %+v %v", after, err)
	}
	makeReady(t, s, "topic", "op")
	binding := before.Pending.Binding
	binding.BootID = "late-boot"
	if _, err := s.AcknowledgeTopicSSH(ctx, "nod_1", "topic", binding); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("first acknowledgment after prepare ended: %v", err)
	}
}

func TestSSHAbandonedRestartAndIdleStopRetireBindings(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "topic")
	old := applySSH(t, s, "topic", "old-boot")
	ready := makeReady(t, s, "topic", "op_1")
	if _, err := s.IntendLifecycle(ctx, "topic", lifecycle.KindRestart, "restart", ready.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AbandonLifecycleOperation(ctx, "topic", "restart", lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Code: "delivery_failed", Message: "node refused operation"}); err != nil {
		t.Fatal(err)
	}
	state, err := s.TopicSSHState(ctx, "topic")
	if err != nil || state.Pending != nil || state.Epoch <= old.Epoch {
		t.Fatalf("abandoned state: %+v %v", state, err)
	}
	if _, err := s.TopicSSHIdentities(ctx, "nod_1", "topic", old); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("abandoned restart revived old boot: %v", err)
	}
	createSandboxTopic(t, s, "idle-topic")
	idle := applySSH(t, s, "idle-topic", "idle-boot")
	makeReady(t, s, "idle-topic", "op_1")
	if _, err := s.ApplyLifecycleIdleStop(ctx, "idle-topic", "daemon", "op_1", 1, idle.Generation); err != nil {
		t.Fatal(err)
	}
	state, err = s.TopicSSHState(ctx, "idle-topic")
	if err != nil || state.Epoch <= idle.Epoch {
		t.Fatalf("idle stop did not retire binding: %+v %v", state, err)
	}
}

func TestSSHConcurrentSignAndDeleteHaveOneRevocationPoint(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	snapshot := importSSH(t, s, 0, sshTestMaterial(t))
	key := snapshot.Keys[0]
	createSandboxTopic(t, s, "topic")
	binding := applySSH(t, s, "topic", "boot")
	start := make(chan struct{})
	deleted := make(chan error, 1)
	type signed struct {
		signature *ssh.Signature
		err       error
	}
	signatures := make(chan signed, 1)
	data := []byte("concurrent-signature")
	go func() {
		<-start
		signature, err := s.SignTopicSSH(ctx, "nod_1", "topic", binding, key.ID, data, 0)
		signatures <- signed{signature, err}
	}()
	go func() { <-start; _, err := s.DeleteSSHKey(ctx, snapshot.Revision, key.ID); deleted <- err }()
	close(start)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	result := <-signatures
	if result.err == nil {
		public, err := sshkeys.PublicKey(key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := public.Verify(data, result.signature); err != nil {
			t.Fatal(err)
		}
	} else if !errors.Is(result.err, ErrSSHKeyNotFound) {
		t.Fatal(result.err)
	}
	if _, err := s.SignTopicSSH(ctx, "nod_1", "topic", binding, key.ID, data, 0); !errors.Is(err, ErrSSHKeyNotFound) {
		t.Fatalf("post-revocation signature: %v", err)
	}
}

func TestSSHContextCannotUpgradeRetiredBootsOrCrossOwnership(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	createSandboxTopic(t, s, "topic")
	state, err := s.TopicSSHContext(t.Context(), "nod_1", "topic", 1)
	if err != nil || state.Pending == nil {
		t.Fatalf("pending context: %+v %v", state, err)
	}
	if _, err := s.TopicSSHContext(t.Context(), "foreign", "topic", 1); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("foreign context: %v", err)
	}
	if _, err := s.TopicSSHContext(t.Context(), "nod_1", "topic", 2); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("wrong generation context: %v", err)
	}
	applySSH(t, s, "topic", "boot")
	archived := true
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	archived = false
	if _, err := s.SetTopicView(t.Context(), "nod_1", "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopicSSHContext(t.Context(), "nod_1", "topic", 1); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("retired context returned upgraded epoch: %v", err)
	}
}

func TestSSHOversizedPublicSnapshotRollsBackSettingsRevision(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	before, err := s.SSHSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	settings := sshkeys.Settings{AdditionalKnownHosts: "#" + strings.Repeat("x", sshkeys.MaxSnapshotBytes/2)}
	if _, err := s.UpdateSSHSettings(t.Context(), before.Revision, settings); !errors.Is(err, sshkeys.ErrSnapshotTooLarge) {
		t.Fatalf("oversized settings: %v", err)
	}
	after, err := s.SSHSettings(t.Context())
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("failed size validation changed settings: %+v %v", after, err)
	}
}
