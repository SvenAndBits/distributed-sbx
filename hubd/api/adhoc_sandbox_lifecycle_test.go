package api_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func TestAdhocSandboxCreatesAndComposesWithoutHostReads(t *testing.T) {
	for _, saved := range []bool{false, true} {
		t.Run(map[bool]string{false: "defaults", true: "saved"}[saved], func(t *testing.T) {
			h := newHub(t, "")
			catcher := &commandCatcher{}
			node := h.online("sandbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "sandbox-file") {
					t.Errorf("ad-hoc sandbox read host checkout: %s", r.URL)
					http.Error(w, "no checkout", http.StatusBadRequest)
					return
				}
				catcher.ServeHTTP(w, r)
			}))
			var hubConfig store.AdhocSandboxConfig
			if saved {
				h.call(http.MethodPut, "/api/adhoc-sandbox-config", map[string]any{"yaml": "cpus: 3\nnetwork:\n  allow: [example.com]\n  silence: [quiet.example.com:443]\n", "generation": 0}, http.StatusOK, &hubConfig)
			}
			body := map[string]any{"requestId": "req_adhoc", "nodeId": node.record.ID, "mcp": true}
			var accepted, replay api.TopicCreateAccepted
			h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &accepted)
			if accepted.Topic.ID == "" || accepted.Topic.ProjectID != 0 || accepted.Topic.Dir != "" || accepted.Lifecycle.Operation == nil || accepted.Lifecycle.Operation.Kind != protocol.OperationPrepare {
				t.Fatalf("accepted = %+v", accepted)
			}
			h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, catcher.caught)
			command := catcher.caught()[0]
			if command.Project != (protocol.ProjectDescriptor{}) || command.Source != nil || command.Repo != "" || command.Dir != "" || command.SandboxStorage == nil || command.SandboxStorage.Settings.Enabled {
				t.Fatalf("unsafe ad-hoc command = %+v", command)
			}
			stamp := command.EffectiveSandboxConfig
			if stamp == nil || stamp.FileHash != "" || stamp.HubGeneration != hubConfig.Generation || stamp.RuntimeConfigHash == "" {
				t.Fatalf("effective stamp = %+v", stamp)
			}
			cfg, err := sandbox.Decode(stamp.YAML)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Build != nil || !cfg.Image.IsZero() {
				t.Fatalf("unexpected default image/build: %+v", cfg)
			}
			if saved {
				if cfg.CPUs == nil || *cfg.CPUs != 3 || !slices.Contains(cfg.Network.Allow, "example.com") || !slices.Equal(stamp.HubAllow, []string{"example.com"}) {
					t.Fatalf("saved composition: %+v stamp %+v", cfg, stamp)
				}
			} else if cfg.CPUs != nil || cfg.Memory != nil || len(stamp.HubAllow) != 0 {
				t.Fatalf("unsaved defaults: %+v", cfg)
			}
			h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &replay)
			if replay.Topic.ID != accepted.Topic.ID || replay.Lifecycle.Operation.ID != accepted.Lifecycle.Operation.ID {
				t.Fatalf("replay = %+v", replay)
			}
			if err := h.store.RecordTopicDenials(t.Context(), accepted.Topic.ID, []protocol.DeniedHost{{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "quiet.example.com", Port: "443", Count: 1, LastSeen: time.Now()}}, nil); err != nil {
				t.Fatal(err)
			}
			var denials api.TopicDenialsResponse
			h.call(http.MethodGet, "/api/topics/"+accepted.Topic.ID+"/denials", nil, http.StatusOK, &denials)
			if len(denials.Denials) != 1 || (len(denials.Denials[0].SilenceMatches) == 1) != saved {
				t.Fatalf("ad-hoc silence = %+v", denials)
			}
		})
	}
}

func TestAdhocSandboxRejectsHostDirectoryAndCloudApprovals(t *testing.T) {
	h := newHub(t, "")
	node := h.enroll("away")
	for _, extra := range []map[string]any{{"dir": "/home/operator"}, {"vault": vault.Selection{Enabled: true}}} {
		body := map[string]any{"nodeId": node.ID}
		for key, value := range extra {
			body[key] = value
		}
		h.call(http.MethodPost, "/api/topics", body, http.StatusBadRequest, nil)
	}
	enabled := true
	var accepted api.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.ID, "docker": enabled}, http.StatusAccepted, &accepted)
	storage, err := h.store.TopicSandboxStorage(t.Context(), accepted.Topic.ID)
	if err != nil || !storage.Desired.Enabled {
		t.Fatalf("explicit Docker enabled = %+v, %v", storage, err)
	}
	h.call(http.MethodPut, "/api/topics/"+accepted.Topic.ID+"/vault", map[string]any{"revision": 0, "selection": vault.Selection{Enabled: true}}, http.StatusBadRequest, nil)
}

func TestAdhocSandboxReconcilesPinnedBootWithoutRepository(t *testing.T) {
	h := newHub(t, "")
	machine := &inventoryNode{}
	node := h.online("sandbox", machine)
	var accepted api.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.record.ID}, http.StatusAccepted, &accepted)
	h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, machine.caught)
	ready := h.api.NodeConnected(node.connected(), alreadyRegistered())
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not finish")
	}
	queries := machine.asked()
	if len(queries) == 0 || len(queries[len(queries)-1].Topics) != 1 {
		t.Fatalf("ad-hoc topic omitted: %+v", queries)
	}
	topic := queries[len(queries)-1].Topics[0]
	if topic.TopicID != accepted.Topic.ID || topic.Project != (protocol.ProjectDescriptor{}) || topic.Source != nil || topic.Dir != "" || topic.EffectiveSandboxConfig == nil {
		encoded, _ := json.Marshal(topic)
		t.Fatalf("inventory inputs = %s", encoded)
	}
}

func TestAdhocSandboxRestartAppliesConfig(t *testing.T) {
	h := newHub(t, "")
	machine := &inventoryNode{}
	node := h.online("sandbox", machine)
	var accepted api.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.record.ID}, http.StatusAccepted, &accepted)
	h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, machine.caught)
	h.settle(node.record.ID, accepted.Topic.ID, accepted.Lifecycle.Operation.ID, accepted.Lifecycle.Generation)
	var cfg store.AdhocSandboxConfig
	h.call(http.MethodPut, "/api/adhoc-sandbox-config", map[string]any{"yaml": "network: {allow: [restart.example.com]}\n", "generation": 0}, http.StatusOK, &cfg)
	state, found, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
	if err != nil || !found {
		t.Fatalf("read lifecycle = %+v, %v", state, err)
	}
	h.call(http.MethodPost, "/api/topics/"+accepted.Topic.ID+"/reset", map[string]any{"mode": "soft", "expectedRevision": state.Revision}, http.StatusNoContent, nil)
	commands := machine.caught()
	last := commands[len(commands)-1]
	if last.Kind != protocol.OperationRestart || last.EffectiveSandboxConfig == nil || last.EffectiveSandboxConfig.HubGeneration != cfg.Generation || !slices.Contains(last.EffectiveSandboxConfig.HubAllow, "restart.example.com") || last.Dir != "" || last.Source != nil {
		t.Fatalf("ad-hoc Restart = %+v", last)
	}
}

func TestAdhocDeletionCleansUpTheSandboxAfterRestart(t *testing.T) {
	h := newHub(t, "")
	catcher := &commandCatcher{}
	kit := &machine{loseCleanup: true}
	node := h.online("admin", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/topic-cleanup" {
			kit.ServeHTTP(w, r)
			return
		}
		catcher.ServeHTTP(w, r)
	}))
	var topic api.ProjectTopic
	var generation uint64
	var want protocol.TopicResources
	var accepted api.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.record.ID}, http.StatusAccepted, &accepted)
	topic = accepted.Topic
	h.awaitLifecycleCommand(topic.ID, accepted.Lifecycle.Operation.ID, catcher.caught)
	h.settle(node.record.ID, topic.ID, accepted.Lifecycle.Operation.ID, accepted.Lifecycle.Generation)
	state, found, err := h.store.Lifecycle(t.Context(), topic.ID)
	if err != nil || !found {
		t.Fatalf("prepared lifecycle = %+v, %v", state, err)
	}
	h.call(http.MethodPost, "/api/topics/"+topic.ID+"/reset", map[string]any{"mode": "soft", "expectedRevision": state.Revision}, http.StatusNoContent, nil)
	caught := catcher.caught()
	restart := caught[len(caught)-1]
	if restart.Kind != protocol.OperationRestart || restart.Generation == 0 {
		t.Fatalf("restart = %+v", restart)
	}
	h.settle(node.record.ID, topic.ID, restart.OperationID, restart.Generation)
	generation = restart.Generation
	identity := protocol.TopicResourceIdentity(topic.ID, generation)
	vm := protocol.SandboxResourceIdentity(topic.ID, generation)
	storage, err := h.store.TopicSandboxStorage(t.Context(), topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	want = protocol.TopicResources{
		VMs: []string{vm}, Snapshots: []string{vm}, Prepared: []string{identity}, Output: []string{identity},
		Signing: []string{identity}, Sentinels: []string{identity}, Minted: []string{identity},
		DockerWorking: []string{storage.WorkingIdentity}, DockerVolumes: []string{storage.VolumeIdentity},
	}
	if topic.ProjectID != 0 {
		t.Fatalf("topic has project: %+v", topic)
	}
	h.call(http.MethodDelete, "/api/topics/"+topic.ID, nil, http.StatusNoContent, nil)
	// A drain started by the topic creation or the last lifecycle report
	// can claim the cleanup before the deletion does, and then sends the
	// command after the 204. The recorded first attempt shows that the
	// command reached the node and was stamped before the clock moves.
	var pending store.Forget
	waitFor(t, "the first cleanup attempt to be recorded", func() bool {
		var err error
		pending, err = h.store.Forget(t.Context(), topic.ID)
		if err != nil {
			t.Fatal(err)
		}
		return pending.Attempts == 1
	})
	commands := kit.cleanupCommands()
	if len(commands) != 1 || commands[0].Generation != generation || commands[0].OperationID == "" || !reflect.DeepEqual(commands[0].Resources, want) {
		t.Fatalf("cleanup commands = %+v, want generation %d resources %+v", commands, generation, want)
	}
	if pending.Generation != generation || pending.OperationID != commands[0].OperationID || pending.GoldenContext != nil || !reflect.DeepEqual(pending.Manifest, want) {
		t.Fatalf("durable cleanup = %+v", pending)
	}
	h.clock(time.Now().Add(api.ForgetRetry + time.Minute))
	h.overview()
	waitFor(t, "ad-hoc cleanup retry", func() bool {
		pending, err := h.store.UnfinishedForgets(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(pending) == 0
	})
	commands = kit.cleanupCommands()
	if len(commands) != 2 || !reflect.DeepEqual(commands[0], commands[1]) {
		t.Fatalf("cleanup retry changed custody: %+v", commands)
	}
	if pending, err := h.store.UnfinishedForgets(t.Context()); err != nil || len(pending) != 0 {
		t.Fatalf("unfinished cleanup = %+v, %v", pending, err)
	}
	if _, found, err := h.store.FindTopic(t.Context(), topic.ID); err != nil || found {
		t.Fatalf("deleted topic remains: %v, %v", found, err)
	}
}
