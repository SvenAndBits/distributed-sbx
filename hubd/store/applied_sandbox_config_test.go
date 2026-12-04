package store

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestAppliedSandboxConfigPromotesOnlySuccessfulBoots(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	created := createSandboxTopic(t, s, "applied")
	pin := func(state LifecycleSnapshot, hash string) {
		t.Helper()
		_, err := s.PinLifecycleCommand(ctx, protocol.LifecycleCommand{TopicID: state.TopicID, OperationID: state.Op.ID, Generation: state.Op.Generation, Kind: protocol.OperationKind(state.Op.Kind), EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("network: {}"), RuntimeConfigHash: hash}}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	assertApplied := func(op, hash string, known bool) {
		t.Helper()
		applied, err := s.AppliedSandboxConfig(ctx, created.TopicID)
		if err != nil {
			t.Fatal(err)
		}
		if op == "" {
			if applied != nil {
				t.Fatalf("unexpected baseline: %+v", applied)
			}
			return
		}
		if applied == nil || applied.OperationID != op || applied.Stamp.RuntimeConfigHash != hash || applied.BuildKnown != known || applied.ResourceGeneration != created.ResourceGeneration {
			t.Fatalf("applied = %+v", applied)
		}
	}
	pin(created, "build-one")
	assertApplied("", "", false)
	_, err := s.ApplyLifecycleProgress(ctx, created.TopicID, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusRunning}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	assertApplied("", "", false)
	ready, err := s.ApplyLifecycleProgress(ctx, created.TopicID, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "daemon", Seq: 2, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	assertApplied(created.Op.ID, "build-one", true)
	restart, err := s.IntendLifecycle(ctx, created.TopicID, lifecycle.KindRestart, "recovered-restart", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pin(restart, "runtime-two")
	recovered, err := s.ApplyLifecycleReconcile(ctx, created.TopicID, lifecycle.Reconcile{OperationID: restart.Op.ID, Generation: restart.Generation, Daemon: "daemon", Seq: 1, Outcome: lifecycle.StatusSucceeded, Evidence: lifecycle.EvidenceReady})
	if err != nil {
		t.Fatal(err)
	}
	assertApplied(restart.Op.ID, "runtime-two", true)
	successID := restart.Op.ID
	restart, err = s.IntendLifecycle(ctx, created.TopicID, lifecycle.KindRestart, "failed-restart", recovered.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pin(restart, "runtime-failed")
	_, err = s.ApplyLifecycleProgress(ctx, created.TopicID, lifecycle.Progress{OperationID: restart.Op.ID, Generation: restart.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusFailed, Failure: &lifecycle.Failure{Category: "configuration", Code: "test", Message: "failed"}}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	assertApplied(successID, "runtime-two", true)
}

func TestAppliedSandboxConfigRecoveredBuildRestoresDeclaredProfile(t *testing.T) {
	for _, tc := range []struct{ name, image, wantImage string }{
		{"constant", "ghcr.io/acme/dev:2", "ghcr.io/acme/dev:2"},
		{"computed", "{$concat: ['ghcr.io/acme/dev:', '2']}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := open(t)
			created := createSandboxTopic(t, s, "recovered-profile")
			stamp := &protocol.EffectiveSandboxConfig{YAML: []byte("image: " + tc.image + "\nbuild: {dockerfile: custom/Recipe}\nharnesses: [opencode]\n"), RuntimeConfigHash: "recovered"}
			if _, err := s.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{TopicID: created.TopicID, OperationID: created.Op.ID, Generation: created.Generation, Kind: protocol.OperationPrepare, EffectiveSandboxConfig: stamp}, nil); err != nil {
				t.Fatal(err)
			}
			recovered, err := s.ApplyLifecycleReconcile(t.Context(), created.TopicID, lifecycle.Reconcile{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "daemon", Seq: 1, Outcome: lifecycle.StatusSucceeded, Evidence: lifecycle.EvidenceReady, Digest: "sha256:resolved"})
			if err != nil {
				t.Fatal(err)
			}
			if recovered.Profile.Image != tc.wantImage || recovered.Profile.Dockerfile != "custom/Recipe" || len(recovered.Profile.Harnesses) != 1 || recovered.Profile.Harnesses[0] != "opencode" || recovered.Digest != "sha256:resolved" {
				t.Fatalf("recovered profile = %+v, digest %s", recovered.Profile, recovered.Digest)
			}
		})
	}
}

func TestAppliedSandboxConfigRestartDoesNotInventBuildKnowledge(t *testing.T) {
	s, _ := open(t)
	ready := storageReady(t, s, "unknown-build")
	restart, err := s.IntendLifecycle(t.Context(), ready.TopicID, lifecycle.KindRestart, "restart", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{TopicID: ready.TopicID, OperationID: restart.Op.ID, Generation: restart.Generation, Kind: protocol.OperationRestart, EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("network: {}"), RuntimeConfigHash: "runtime"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyLifecycleProgress(t.Context(), ready.TopicID, lifecycle.Progress{OperationID: restart.Op.ID, Generation: restart.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon"); err != nil {
		t.Fatal(err)
	}
	applied, err := s.AppliedSandboxConfig(t.Context(), ready.TopicID)
	if err != nil || applied == nil || applied.BuildKnown {
		t.Fatalf("restart baseline = %+v, %v", applied, err)
	}
	current, _, err := s.Lifecycle(t.Context(), ready.TopicID)
	if err != nil {
		t.Fatal(err)
	}
	recreate, err := s.IntendLifecycle(t.Context(), ready.TopicID, lifecycle.KindRecreate, "known-recreate", current.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{TopicID: ready.TopicID, OperationID: recreate.Op.ID, Generation: recreate.Generation, Kind: protocol.OperationRecreate, EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("network: {}"), RuntimeConfigHash: "new-build"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyLifecycleProgress(t.Context(), ready.TopicID, lifecycle.Progress{OperationID: recreate.Op.ID, Generation: recreate.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: storageCleanup(s, ready.TopicID, recreate.Op.ID, recreate.Generation)}, "daemon"); err != nil {
		t.Fatal(err)
	}
	applied, err = s.AppliedSandboxConfig(t.Context(), ready.TopicID)
	if err != nil || applied == nil || !applied.BuildKnown || applied.ResourceGeneration != recreate.Generation || applied.Stamp.RuntimeConfigHash != "new-build" {
		t.Fatalf("recreate baseline = %+v, %v", applied, err)
	}
}
