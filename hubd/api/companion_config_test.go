package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestCompanionBuildDriftSurvivesRuntimeRestart(t *testing.T) {
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	commands := make(chan protocol.LifecycleCommand, 4)
	node := h.online("companion node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			commands <- command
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
	bundle, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "build: {dockerfile: custom/Recipe, args: {VERSION: one}}\nharnesses: [claude-code]\n", Dockerfile: "FROM alpine\n", DockerfileEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	created := h.createTopic(map[string]any{"nodeId": node.record.ID, "name": "recipe", "projectId": h.projectID(t, "acme/payments-api"), "dir": "/work"})
	receive := func() protocol.LifecycleCommand {
		t.Helper()
		select {
		case command := <-commands:
			return command
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
			return protocol.LifecycleCommand{}
		}
	}
	boot := receive()
	if boot.EffectiveSandboxConfig == nil || boot.EffectiveSandboxConfig.Dockerfile == nil || boot.EffectiveSandboxConfig.Dockerfile.Path != "custom/Recipe" || string(boot.EffectiveSandboxConfig.Dockerfile.Bytes) != bundle.Dockerfile {
		t.Fatalf("boot companion = %+v", boot.EffectiveSandboxConfig)
	}
	ready, err := h.store.ApplyLifecycleProgress(t.Context(), created.Topic.ID, lifecycle.Progress{OperationID: boot.OperationID, Generation: boot.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Digest: "sha256:old", Profile: &lifecycle.Profile{Dockerfile: "custom/Recipe", Harnesses: []string{"claude-code"}}}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	bundle.Dockerfile = "FROM debian\n"
	bundle, err = h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), bundle)
	if err != nil {
		t.Fatal(err)
	}
	var drift api.TopicConfigDriftResponse
	h.call(http.MethodGet, "/api/topics/"+created.Topic.ID+"/config-drift", nil, http.StatusOK, &drift)
	if !drift.BuildKnown || !drift.BuildChanged || drift.RuntimeChanged || !drift.Changed {
		t.Fatalf("build-only drift = %+v", drift)
	}
	bundle.YAML = "build: {dockerfile: changed/Recipe, args: {VERSION: two}}\nharnesses: [opencode]\nnetwork: {allow: [runtime.example.com]}\n"
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), bundle); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, "/api/topics/"+created.Topic.ID+"/config-drift", nil, http.StatusOK, &drift)
	if !drift.BuildChanged || !drift.RuntimeChanged {
		t.Fatalf("combined drift = %+v", drift)
	}
	h.call(http.MethodPost, "/api/topics/"+created.Topic.ID+"/reset", map[string]any{"mode": "soft", "expectedRevision": ready.Revision}, http.StatusNoContent, nil)
	restart := receive()
	if restart.Kind != protocol.OperationRestart || restart.EffectiveSandboxConfig.Dockerfile.Path != "custom/Recipe" || string(restart.EffectiveSandboxConfig.Dockerfile.Bytes) != "FROM alpine\n" {
		t.Fatalf("restart used new recipe = %+v", restart)
	}
	same, err := sandbox.SameBuildDeclaration(boot.EffectiveSandboxConfig, restart.EffectiveSandboxConfig)
	if err != nil || !same {
		t.Fatalf("restart changed immutable declaration: %v, %v", same, err)
	}
	if restart.EffectiveSandboxConfig.RuntimeConfigHash == boot.EffectiveSandboxConfig.RuntimeConfigHash {
		t.Fatal("restart omitted runtime edit")
	}
	if _, err := h.store.ApplyLifecycleProgress(t.Context(), created.Topic.ID, lifecycle.Progress{OperationID: restart.OperationID, Generation: restart.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon"); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, "/api/topics/"+created.Topic.ID+"/config-drift", nil, http.StatusOK, &drift)
	if !drift.BuildKnown || !drift.BuildChanged || drift.RuntimeChanged || !drift.Changed {
		t.Fatalf("post-restart drift = %+v", drift)
	}
	// Provenance remains a checkout observation and cannot overwrite Applied.
	if _, err := h.store.SetTopicProvenance(t.Context(), created.Topic.ID, "newer-observation", "head"); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, "/api/topics/"+created.Topic.ID+"/config-drift", nil, http.StatusOK, &drift)
	if drift.RuntimeChanged || !drift.BuildChanged {
		t.Fatalf("provenance replaced success baseline = %+v", drift)
	}
}
