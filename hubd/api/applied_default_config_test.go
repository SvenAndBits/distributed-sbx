package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestDefaultImageAppliedBaselineSupportsRestartAndDrift(t *testing.T) {
	const pin = "3.0.0"
	for _, mode := range []string{"prepare-success", "recovered-prepare", "unknown-build-restart"} {
		t.Run(mode, func(t *testing.T) {
			h := newHub(t, "")
			h.useProjectMetadata(t, "acme/payments-api", 71)
			boots := make(chan protocol.LifecycleCommand, 2)
			node := h.online("default image node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
					if err := json.NewEncoder(w).Encode(protocol.SandboxFile{Present: false}); err != nil {
						t.Error(err)
					}
					return
				}
				if r.URL.Path == "/topic-lifecycle" {
					var command protocol.LifecycleCommand
					if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
						t.Error(err)
						return
					}
					boots <- command
					w.WriteHeader(http.StatusAccepted)
					if err := json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID}); err != nil {
						t.Error(err)
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("[]"))
			}))
			if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/payments-api")); err != nil {
				t.Fatal(err)
			}
			if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network: {}"}); err != nil {
				t.Fatal(err)
			}
			var topicID string
			if mode == "unknown-build-restart" {
				created, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "unknown-default", NodeID: node.record.ID, Name: "default", ProjectID: h.projectID(t, "acme/payments-api"), Repo: "acme/payments-api", Dir: "/work", ImageTag: pin}, "old-prepare", store.ExecutionProfile{})
				if err != nil {
					t.Fatal(err)
				}
				ready, err := h.store.ApplyLifecycleProgress(t.Context(), created.TopicID, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
				if err != nil {
					t.Fatal(err)
				}
				topicID = created.TopicID
				h.call(http.MethodPost, "/api/topics/"+topicID+"/reset", map[string]any{"mode": "soft", "expectedRevision": ready.Revision}, http.StatusNoContent, nil)
			} else {
				created := h.createTopic(map[string]any{"nodeId": node.record.ID, "name": "default", "projectId": h.projectID(t, "acme/payments-api"), "dir": "/work", "imageTag": pin})
				topicID = created.Topic.ID
			}
			boot := <-boots
			if boot.EffectiveSandboxConfig == nil || !strings.Contains(string(boot.EffectiveSandboxConfig.YAML), "harnesses: []") {
				t.Fatal("Prepare fixture does not reproduce canonical default harness serialization")
			}
			assertGrants := func(command protocol.LifecycleCommand) {
				t.Helper()
				cfg, err := sandbox.Decode(command.EffectiveSandboxConfig.YAML)
				if err != nil {
					t.Fatal(err)
				}
				// A default-image configuration declares no harness, so it
				// selects no login.
				var want []string
				if command.ImageTag != pin || !slices.Equal(cfg.Secrets.Services, want) {
					t.Fatalf("%s pin = %q, grants = %v, want %s and %v", command.Kind, command.ImageTag, cfg.Secrets.Services, pin, want)
				}
			}
			assertGrants(boot)
			var ready store.LifecycleSnapshot
			var err error
			if mode == "recovered-prepare" {
				ready, err = h.store.ApplyLifecycleReconcile(t.Context(), topicID, lifecycle.Reconcile{OperationID: boot.OperationID, Generation: boot.Generation, Daemon: "daemon", Seq: 1, Outcome: lifecycle.StatusSucceeded, Evidence: lifecycle.EvidenceReady})
			} else {
				ready, err = h.store.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{OperationID: boot.OperationID, Generation: boot.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Profile: &lifecycle.Profile{}}, "daemon")
			}
			if err != nil {
				t.Fatal(err)
			}
			known := mode != "unknown-build-restart"
			assertBaseline := func() {
				t.Helper()
				applied, err := h.store.AppliedSandboxConfig(t.Context(), topicID)
				if err != nil || applied == nil || applied.BuildKnown != known {
					t.Fatalf("applied baseline = %+v, %v", applied, err)
				}
				state, _, err := h.store.Lifecycle(t.Context(), topicID)
				if err != nil || state.Profile.Harnesses != nil || state.Profile.Image != "" || state.Profile.Dockerfile != "" {
					t.Fatalf("default execution profile = %+v, %v", state.Profile, err)
				}
				var drift api.TopicConfigDriftResponse
				h.call(http.MethodGet, "/api/topics/"+topicID+"/config-drift", nil, http.StatusOK, &drift)
				if drift.ConfigError != "" || drift.Changed || drift.RuntimeChanged || drift.BuildChanged || drift.BuildKnown != known {
					t.Fatalf("default drift = %+v", drift)
				}
			}
			assertBaseline()
			h.call(http.MethodPost, "/api/topics/"+topicID+"/reset", map[string]any{"mode": "soft", "expectedRevision": ready.Revision}, http.StatusNoContent, nil)
			restart := <-boots
			if restart.Kind != protocol.OperationRestart || restart.EffectiveSandboxConfig.RuntimeConfigHash != boot.EffectiveSandboxConfig.RuntimeConfigHash {
				t.Fatal("default Restart changed the original runtime fingerprint")
			}
			assertGrants(restart)
			if _, err := h.store.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{OperationID: restart.OperationID, Generation: restart.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon"); err != nil {
				t.Fatal(err)
			}
			assertBaseline()
		})
	}
}
