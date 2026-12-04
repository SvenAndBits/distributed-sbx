package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"go.yaml.in/yaml/v4"
)

func alreadyRegistered() <-chan struct{} {
	registered := make(chan struct{})
	close(registered)
	return registered
}

// inventoryNode is a node that answers the reconnect query with a scripted
// inventory — and takes lifecycle commands the way a real node does, so the
// drain that follows reconciliation finds a working machine.
type inventoryNode struct {
	mu       sync.Mutex
	queries  []protocol.LifecycleQuery
	commands []protocol.LifecycleCommand
	// answer builds the inventory for a query.
	answer func(protocol.LifecycleQuery) protocol.LifecycleInventory
}

func (i *inventoryNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if sandboxFileFixture(w, r) {
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/topic-lifecycle-inventory" {
		var query protocol.LifecycleQuery
		_ = json.NewDecoder(r.Body).Decode(&query)
		i.mu.Lock()
		i.queries = append(i.queries, query)
		answer := i.answer
		i.mu.Unlock()

		inventory := protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{}}
		if answer != nil {
			inventory = answer(query)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(inventory)

		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/topic-lifecycle" {
		var command protocol.LifecycleCommand
		_ = json.NewDecoder(r.Body).Decode(&command)
		i.mu.Lock()
		i.commands = append(i.commands, command)
		i.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{
			TopicID: command.TopicID, OperationID: command.OperationID,
		})

		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("[]"))
}

func (i *inventoryNode) asked() []protocol.LifecycleQuery {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Clone(i.queries)
}

func (i *inventoryNode) caught() []protocol.LifecycleCommand {
	i.mu.Lock()
	defer i.mu.Unlock()

	return slices.Clone(i.commands)
}

func awaitLifecycleState(t *testing.T, h *hub, topicID string, want lifecycle.State) store.LifecycleSnapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap, found, err := h.store.Lifecycle(t.Context(), topicID)
		if err != nil {
			t.Fatalf("read lifecycle: %v", err)
		}
		if found && snap.State == want {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("lifecycle never reached %s: found %v, %+v", want, found, snap.Record)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A reconnecting node's inventory completes the operation a dead daemon left
// behind: the record reaches ready with its digest, and nothing is owed on
// the delivery queue afterwards.
func TestReconnectCompletesAnInterruptedOperation(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	machine := &inventoryNode{}
	node := h.online("a node", machine)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID
	operationID := accepted.Lifecycle.Operation.ID

	machine.mu.Lock()
	machine.answer = func(query protocol.LifecycleQuery) protocol.LifecycleInventory {
		reports := []protocol.LifecycleReconcileReport{}
		for _, topic := range query.Topics {
			if topic.TopicID != topicID {
				continue
			}
			reports = append(reports, protocol.LifecycleReconcileReport{
				TopicID: topicID, Daemon: "ins_reborn", Seq: 1,
				OperationID: operationID, Outcome: protocol.OperationSucceeded,
				Digest: "sha256:abc", Evidence: protocol.LifecycleEvidenceReady, Generation: 1,
			})
		}

		return protocol.LifecycleInventory{Reports: reports}
	}
	machine.mu.Unlock()

	ready := h.api.NodeConnected(node.connected(), alreadyRegistered())

	snap := awaitLifecycleState(t, h, topicID, lifecycle.StateReady)
	if snap.Op.Status != lifecycle.StatusSucceeded || snap.Digest != "sha256:abc" {
		t.Fatalf("completed = %+v op %+v", snap.Record, snap.Op)
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation gate never opened")
	}
	queries := machine.asked()
	if len(queries) != 1 || queries[0].Topics[0].Generation != snap.ResourceGeneration || snap.ResourceGeneration != 1 {
		t.Fatalf("initial preparation queried the wrong generation: %+v", queries)
	}
	waitFor(t, "the delivery queue to empty", func() bool {
		pending, err := h.store.PendingLifecycleDeliveries(t.Context())
		if err != nil {
			t.Fatalf("read the queue: %v", err)
		}

		return len(pending) == 0
	})
	if asked := machine.asked(); len(asked) == 0 || len(asked[0].Topics) != 1 ||
		asked[0].Topics[0].TopicID != topicID {
		t.Fatalf("query = %+v", asked)
	}
}

func TestReconnectUsesPinnedBootConfigAfterCheckoutBecomesInvalid(t *testing.T) {
	h := newRelayHub(t)
	h.useProjectMetadata(t, "acme/payments-api", 71)
	if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/payments-api")); err != nil {
		t.Fatal(err)
	}
	initial, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "relay:\n  leases:\n    - {key: web, subdomain: app, port: 3000}\n"})
	if err != nil {
		t.Fatal(err)
	}
	machine := &inventoryNode{}
	node := h.online("a node", machine)
	created := h.createTopic(map[string]any{
		"requestId": "req_reconcile_boot_pin", "nodeId": node.record.ID, "name": "web",
		"projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api",
	})
	opID := created.Lifecycle.Operation.ID
	var pinned *protocol.LifecycleCommand
	waitFor(t, "pinned first boot", func() bool {
		var err error
		pinned, err = h.store.LifecycleCommand(t.Context(), created.Topic.ID, opID)
		if err != nil {
			t.Fatal(err)
		}
		return pinned != nil
	})
	if pinned.EffectiveSandboxConfig == nil || pinned.Relay == nil {
		t.Fatalf("incomplete boot pin: %+v", pinned)
	}
	var expiry string
	waitFor(t, "guest leaf delivery", func() bool {
		machine.mu.Lock()
		defer machine.mu.Unlock()
		for _, command := range machine.commands {
			if command.OperationID == opID && command.RelayTLS != nil {
				expiry = command.RelayTLS.ExpiresAt
				return true
			}
		}
		return false
	})
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network: [broken", Generation: initial.Generation}); err != nil {
		t.Fatal(err)
	}
	machine.mu.Lock()
	machine.answer = func(query protocol.LifecycleQuery) protocol.LifecycleInventory {
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{
			TopicID: created.Topic.ID, Daemon: "replacement", Seq: 1, OperationID: opID,
			Generation: 1, Outcome: protocol.OperationSucceeded, Evidence: protocol.LifecycleEvidenceReady,
			RelayLeafExpiresAt: expiry,
		}}}
	}
	machine.mu.Unlock()
	select {
	case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation gate never opened")
	}
	queries := machine.asked()
	if len(queries) != 1 || len(queries[0].Topics) != 1 ||
		!reflect.DeepEqual(queries[0].Topics[0].EffectiveSandboxConfig, pinned.EffectiveSandboxConfig) ||
		queries[0].Topics[0].ExpectedBootOperationID != opID {
		t.Fatalf("inventory did not use pinned config: %+v", queries)
	}
	snap, found, err := h.store.Lifecycle(t.Context(), created.Topic.ID)
	if err != nil || !found || snap.State != lifecycle.StateReady || snap.Op.Kind != lifecycle.KindRearmRelay || snap.Op.Status != lifecycle.StatusAccepted || snap.ArmedRelay.Relay == nil || len(snap.ArmedRelay.Leases) != 1 {
		t.Fatalf("recovered boot lost pinned relay: %+v, found=%v, err=%v", snap, found, err)
	}
	// The reconnect's ready channel closes once evidence is applied, not once
	// the drain has delivered: a drain already in flight from topic creation
	// makes the reconnect's own drain hand its pass to that rerun.
	var rearm protocol.LifecycleCommand
	waitFor(t, "rearm delivery", func() bool {
		for _, command := range machine.caught() {
			if command.OperationID == snap.Op.ID {
				rearm = command
				return true
			}
		}
		return false
	})
	if rearm.Kind != protocol.OperationRearmRelay || rearm.RelayTLS == nil || rearm.EffectiveSandboxConfig != nil ||
		!reflect.DeepEqual(rearm.Relay, pinned.Relay) || !reflect.DeepEqual(rearm.RelayLeases, pinned.RelayLeases) {
		t.Fatalf("reconnect did not deliver fresh TLS using the armed boot despite invalid current config: %+v", rearm)
	}
}

func TestReconnectDoesNotStampEditedConfigForPinnedSuspend(t *testing.T) {
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/payments-api")); err != nil {
		t.Fatal(err)
	}
	initial, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  allow: [built.example.com]\n"})
	if err != nil {
		t.Fatal(err)
	}
	machine := &inventoryNode{}
	node := h.online("sandbox node", machine)
	created := h.createTopic(map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	})
	topicID := created.Topic.ID
	bootID := created.Lifecycle.Operation.ID
	var boot *protocol.LifecycleCommand
	waitFor(t, "pinned boot", func() bool {
		boot, err = h.store.LifecycleCommand(t.Context(), topicID, bootID)
		if err != nil {
			t.Fatal(err)
		}
		return boot != nil
	})
	if boot.EffectiveSandboxConfig == nil {
		t.Fatalf("boot config was not pinned: %+v", boot)
	}
	if _, err := h.store.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{
		OperationID: bootID, Generation: 1, Daemon: "ins_reborn", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "ins_reborn"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SetTopicProvenance(t.Context(), topicID, boot.EffectiveSandboxConfig.RuntimeConfigHash, "head"); err != nil {
		t.Fatal(err)
	}
	ready := awaitLifecycleState(t, h, topicID, lifecycle.StateReady)
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  allow: [edited.example.com]\n", Generation: initial.Generation}); err != nil {
		t.Fatal(err)
	}
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	config, err := sandbox.Compose([]byte("network:\n  allow: [edited.example.com]\n"), nil, catalog)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := sandbox.RuntimeConfigHash(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if hash == boot.EffectiveSandboxConfig.RuntimeConfigHash {
		t.Fatal("edited config did not differ from built config")
	}
	suspended, err := h.store.IntendLifecycle(t.Context(), topicID, lifecycle.KindSuspend, "op_suspend_interrupted", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{
		TopicID: topicID, OperationID: suspended.Op.ID, Kind: protocol.OperationSuspend,
		EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: encoded, RuntimeConfigHash: hash},
	}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	queries := machine.asked()
	if len(queries) != 1 || len(queries[0].Topics) != 1 || queries[0].Topics[0].EffectiveSandboxConfig == nil || queries[0].Topics[0].EffectiveSandboxConfig.RuntimeConfigHash != boot.EffectiveSandboxConfig.RuntimeConfigHash || queries[0].Topics[0].ExpectedBootOperationID != boot.OperationID {
		t.Fatalf("edited config was stamped on built VM during suspend: %+v", queries)
	}
}

func TestSandboxReconnectClassifiesInvalidHubConfigurationWithoutDroppingNode(t *testing.T) {
	h := newHub(t, "")
	var query protocol.LifecycleQuery
	machine := &inventoryNode{answer: func(received protocol.LifecycleQuery) protocol.LifecycleInventory {
		query = received
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: "top_vm", Daemon: "ins_reborn", Seq: 1, OperationID: "seed", Generation: 1, Outcome: protocol.OperationSucceeded, Evidence: protocol.LifecycleEvidenceReady}}}
	}}
	node := h.online("sandbox node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
			_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: [broken")})
			return
		}
		machine.ServeHTTP(w, r)
	}))
	if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "top_vm", NodeID: node.record.ID, Name: "sandbox", ProjectID: h.projectID(t, "acme/payments-api"), Repo: "acme/payments-api", Dir: "/srv/work"}, "seed", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	snapshot, found, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil || !found || snapshot.State != lifecycle.StateFailed || snapshot.Op == nil || snapshot.Op.Failure == nil || snapshot.Op.Failure.Code != "config_unreadable" || len(query.Topics) != 1 {
		t.Fatalf("reconnect config verdict: %+v query %+v error %v", snapshot, query, err)
	}
}

func TestReconnectDoesNotStampChangedConfigurationOnBuiltVM(t *testing.T) {
	for _, fixture := range []struct {
		name, file string
		matching   bool
	}{
		{name: "built config", file: "network:\n  allow: [built.example.com]\n", matching: true},
		{name: "changed checkout", file: "network:\n  allow: [changed.example.com]\n"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			h := newHub(t, "")
			var asked protocol.LifecycleQuery
			machine := &inventoryNode{answer: func(query protocol.LifecycleQuery) protocol.LifecycleInventory {
				asked = query
				return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: "top_vm", Daemon: "ins_reborn", Seq: 1, OperationID: "seed", Generation: 1, Outcome: protocol.OperationSucceeded, Evidence: protocol.LifecycleEvidenceReady}}}
			}}
			node := h.online("sandbox node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
					_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte(fixture.file)})
					return
				}
				machine.ServeHTTP(w, r)
			}))
			if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "top_vm", NodeID: node.record.ID, Name: "sandbox", ProjectID: h.projectID(t, "acme/payments-api"), Repo: "acme/payments-api", Dir: "/srv/work"}, "seed", store.ExecutionProfile{}); err != nil {
				t.Fatal(err)
			}
			if _, err := h.store.ApplyLifecycleProgress(t.Context(), "top_vm", lifecycle.Progress{OperationID: "seed", Generation: 1, Daemon: "ins_reborn", Seq: 1, Status: lifecycle.StatusSucceeded}, "ins_reborn"); err != nil {
				t.Fatal(err)
			}
			catalog, err := sandbox.DefaultCatalog()
			if err != nil {
				t.Fatal(err)
			}
			built, err := sandbox.Compose([]byte("network:\n  allow: [built.example.com]\n"), nil, catalog)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := yaml.Marshal(built)
			if err != nil {
				t.Fatal(err)
			}
			hash, err := sandbox.RuntimeConfigHash(encoded)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.store.SetTopicProvenance(t.Context(), "top_vm", hash, "head"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			if len(asked.Topics) != 1 || (asked.Topics[0].EffectiveSandboxConfig != nil) != fixture.matching {
				t.Fatalf("recovered VM received wrong stamp: %+v", asked)
			}
			var drift api.TopicConfigDriftResponse
			h.call(http.MethodGet, "/api/topics/top_vm/config-drift", nil, http.StatusOK, &drift)
			if !drift.Recorded || drift.Changed == fixture.matching {
				t.Fatalf("restart signal: %+v", drift)
			}
		})
	}
}

func TestReconnectConfirmsCheckoutAfterRecoveringRecreateCompletion(t *testing.T) {
	t.Parallel()
	for _, connection := range []string{"current", "disconnected"} {
		t.Run(connection, func(t *testing.T) {
			t.Parallel()
			testRecoveredCheckoutConfirmation(t, connection == "disconnected")
		})
	}
}

func testRecoveredCheckoutConfirmation(t *testing.T, disconnect bool) {
	t.Helper()
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	machine := &inventoryNode{}
	boots := make(chan protocol.LifecycleCommand, 1)
	node := h.online("recreated node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		machine.ServeHTTP(w, r)
		if r.URL.Path == "/topic-lifecycle" {
			machine.mu.Lock()
			command := machine.commands[len(machine.commands)-1]
			machine.mu.Unlock()
			select {
			case boots <- command:
			case <-r.Context().Done():
			}
		}
	}))
	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.record.ID, "name": "recovered", "projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api"}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID
	// Bound fixture delivery independently from the suite deadline: a failed
	// preparation must report its lifecycle failure rather than block recovery.
	bootCtx, cancelBoot := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelBoot()
	var initialBoot protocol.LifecycleCommand
	select {
	case initialBoot = <-boots:
	case <-bootCtx.Done():
		state, found, err := h.store.Lifecycle(t.Context(), topicID)
		t.Fatalf("initial sandbox command was not delivered: %v; lifecycle found=%v state=%+v operation=%+v failure=%+v read error=%v", bootCtx.Err(), found, state.Record, state.Op, state.Failure, err)
	}
	if err := initialBoot.Project.Validate(); err != nil {
		t.Fatalf("initial boot has no project: %+v %v", initialBoot, err)
	}
	if initialBoot.Project.UpstreamID == nil || *initialBoot.Project.UpstreamID != 71 || initialBoot.Source == nil {
		t.Fatalf("initial sandbox boot has no verified project identity or source: %+v", initialBoot)
	}
	if err := initialBoot.Source.ValidateProject(initialBoot.Project); err != nil {
		t.Fatalf("initial boot source invalid: %+v %v", initialBoot, err)
	}
	if initialBoot.OperationID != accepted.Lifecycle.Operation.ID || initialBoot.EffectiveSandboxConfig == nil {
		t.Fatal("fixture has no custodied initial boot stamp")
	}
	machine.mu.Lock()
	machine.answer = func(protocol.LifecycleQuery) protocol.LifecycleInventory {
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: topicID, Daemon: "ins_reborn", Seq: 1, OperationID: accepted.Lifecycle.Operation.ID, Generation: 1, Outcome: protocol.OperationSucceeded, Evidence: protocol.LifecycleEvidenceReady}}}
	}
	machine.mu.Unlock()
	select {
	case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
	case <-time.After(5 * time.Second):
		t.Fatal("initial reconciliation did not finish")
	}
	initial := awaitLifecycleState(t, h, topicID, lifecycle.StateReady)
	recreate, err := h.store.IntendLifecycle(t.Context(), topicID, lifecycle.KindRecreate, "op_recreate_lost", initial.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if recreate.Generation != 2 || recreate.ResourceGeneration != 1 {
		t.Fatalf("fixture has no lagging resource generation: %+v", recreate)
	}
	// A lost terminal report still has the complete persisted delivery command.
	// Without it this fixture would invent success for an undelivered operation.
	command := initialBoot
	command.OperationID, command.Kind, command.Generation, command.Revision = recreate.Op.ID, protocol.OperationRecreate, recreate.Generation, recreate.Revision
	command.Cleanup = recreate.RecreateCleanup
	command.SandboxStorage, err = h.store.SandboxStorageCommand(t.Context(), topicID, recreate.Op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.PinLifecycleCommand(t.Context(), command, nil); err != nil {
		t.Fatal(err)
	}
	absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	proof := &protocol.CleanupAck{TopicID: topicID, OperationID: recreate.Op.ID, Generation: 2, CompletedAt: time.Now().UTC(), Terminals: absent, VMs: absent, Snapshots: absent, Prepared: absent, Output: absent, Signing: absent, Sentinels: absent, Minted: absent, DockerWorking: absent, DockerVolumes: absent}
	var sequence uint64 = 1
	machine.mu.Lock()
	machine.queries = nil
	machine.answer = func(protocol.LifecycleQuery) protocol.LifecycleInventory {
		sequence++
		if disconnect && sequence == 3 {
			// Drop registry authority while the second HTTP response is in
			// flight, then return late evidence that would otherwise fail ready.
			h.fleet.Disconnect(node.record.ID)
			return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: topicID, Daemon: "ins_reborn", Seq: sequence, Evidence: protocol.LifecycleEvidenceNone}}}
		}
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: topicID, Daemon: "ins_reborn", Seq: sequence, OperationID: recreate.Op.ID, Generation: 2, Outcome: protocol.OperationSucceeded, Evidence: protocol.LifecycleEvidenceReady, Cleanup: proof}}}
	}
	machine.mu.Unlock()
	select {
	case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
	case <-time.After(5 * time.Second):
		t.Fatal("recreate reconciliation did not finish")
	}
	queries := machine.asked()
	if len(queries) != 2 || len(queries[0].Topics) != 1 || len(queries[1].Topics) != 1 || queries[0].Topics[0].Generation != 1 || queries[1].Topics[0].Generation != 2 || queries[1].Topics[0].Dir != "/srv/projects/payments-api" {
		t.Fatalf("missing generation-bound metadata confirmation: %+v", queries)
	}
	for _, query := range queries {
		if query.Topics[0].ExpectedBootOperationID != recreate.Op.ID || query.Topics[0].EffectiveSandboxConfig == nil || query.Topics[0].EffectiveSandboxConfig.RuntimeConfigHash != command.EffectiveSandboxConfig.RuntimeConfigHash {
			t.Fatalf("recovered boot owner/stamp = %+v", query.Topics[0])
		}
	}
	applied, err := h.store.AppliedSandboxConfig(t.Context(), topicID)
	if err != nil || applied == nil || applied.OperationID != recreate.Op.ID {
		t.Fatalf("confirmation has no successful Applied owner = %+v, %v", applied, err)
	}
	ready := awaitLifecycleState(t, h, topicID, lifecycle.StateReady)
	if ready.Generation != 2 || ready.ResourceGeneration != 2 {
		t.Fatalf("recreate generation not preserved: %+v", ready)
	}
}

// A dead daemon's process_lost answer fails the operation through the hub.
func TestReconnectFailsAProcessLostOperation(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	machine := &inventoryNode{}
	node := h.online("a node", machine)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID

	machine.mu.Lock()
	machine.answer = func(protocol.LifecycleQuery) protocol.LifecycleInventory {
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{
			TopicID: topicID, Daemon: "ins_reborn", Seq: 1,
			OperationID: accepted.Lifecycle.Operation.ID, Generation: 1,
			Outcome: protocol.OperationFailed,
			Failure: &protocol.LifecycleFailure{
				Category: "infrastructure", Code: "process_lost",
				Message: "the daemon running this operation is gone", Generation: 1,
			},
			Evidence: protocol.LifecycleEvidenceNone,
		}}}
	}
	machine.mu.Unlock()
	h.api.NodeConnected(node.connected(), alreadyRegistered())

	failed := awaitLifecycleState(t, h, topicID, lifecycle.StateFailed)
	if failed.Op.Status != lifecycle.StatusFailed || failed.Op.Failure == nil ||
		failed.Op.Failure.Code != "process_lost" {
		t.Fatalf("operation = %+v", failed.Op)
	}
}

// Contradictory evidence fails an established record; a node that cannot
// answer changes nothing durable.
func TestReconnectContradictionAndSilence(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	machine := &inventoryNode{}
	node := h.online("a node", machine)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID
	h.awaitLifecycleCommand(topicID, accepted.Lifecycle.Operation.ID, machine.caught)
	if _, err := h.store.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{
		OperationID: accepted.Lifecycle.Operation.ID, Generation: 1,
		Daemon: "ins_" + node.record.ID, Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "ins_"+node.record.ID); err != nil {
		t.Fatalf("make ready: %v", err)
	}

	machine.mu.Lock()
	machine.answer = func(protocol.LifecycleQuery) protocol.LifecycleInventory {
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{
			TopicID: topicID, Daemon: "ins_reborn", Seq: 1,
			Evidence: protocol.LifecycleEvidenceContradictory, Generation: 1,
		}}}
	}
	machine.mu.Unlock()
	h.api.NodeConnected(node.connected(), alreadyRegistered())

	failed := awaitLifecycleState(t, h, topicID, lifecycle.StateFailed)
	if failed.Failure == nil || failed.Failure.Code != "environment_contradictory" {
		t.Fatalf("failed = %+v", failed.Record)
	}
	if failed.Op.Status != lifecycle.StatusSucceeded {
		t.Fatalf("the retained operation was rewritten: %+v", failed.Op)
	}

	// A node that is away again by the time reconciliation asks: it is not
	// queried at all, and nothing durable moves. The query count is the
	// falsifiable half — a failed record with a terminal operation cannot be
	// moved by any evidence-only snapshot, so the revision alone could not
	// catch a hub that asked anyway. Stop waits out the background pass
	// before either assertion.
	before := failed.Revision
	queried := len(machine.asked())
	h.fleet.Disconnect(node.record.ID)
	h.api.NodeConnected(node.connected(), alreadyRegistered())
	h.api.Stop()
	if asked := machine.asked(); len(asked) != queried {
		t.Fatalf("a disconnected node was queried: %d asks, had %d", len(asked), queried)
	}
	after, _, err := h.store.Lifecycle(t.Context(), topicID)
	if err != nil || after.Revision != before {
		t.Fatalf("silence moved the record: %+v err %v", after.Record, err)
	}
}

// Evidence the hub cannot apply is history the node will re-send on every
// reconnect: a recreate the node calls succeeded with no cleanup proof fails
// the operation it answers for, and the node stays connected. Disconnecting
// would take every topic on the machine down in a loop nothing ends.
func TestReconnectDropsInvalidEvidenceWithoutDisconnecting(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	machine := &inventoryNode{}
	node := h.online("a node", machine)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2}, http.StatusNoContent, nil)
	recreating, found, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil || !found || recreating.Op == nil || recreating.Op.Kind != lifecycle.KindRecreate {
		t.Fatalf("recreate not intended: found %v, err %v, %+v", found, err, recreating.Record)
	}
	instance := "ins_" + node.record.ID
	if _, err := h.store.ApplyLifecycleProgress(t.Context(), "top_vm", lifecycle.Progress{
		OperationID: recreating.Op.ID, Generation: 2, Daemon: instance, Seq: 1,
		Status: lifecycle.StatusRunning, Phase: "cleaning up",
	}, instance); err != nil {
		t.Fatalf("start the recreate: %v", err)
	}

	machine.mu.Lock()
	machine.answer = func(protocol.LifecycleQuery) protocol.LifecycleInventory {
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{
			TopicID: "top_vm", Daemon: "ins_reborn", Seq: 1,
			OperationID: recreating.Op.ID, Generation: 2,
			Outcome:  protocol.OperationSucceeded,
			Evidence: protocol.LifecycleEvidenceReady,
		}}}
	}
	machine.mu.Unlock()
	h.api.NodeConnected(node.connected(), alreadyRegistered())

	failed := awaitLifecycleState(t, h, "top_vm", lifecycle.StateFailed)
	if failed.Op.Status != lifecycle.StatusFailed || failed.Op.Failure == nil ||
		failed.Op.Failure.Code != "reconcile_evidence_invalid" {
		t.Fatalf("operation = %+v", failed.Op)
	}
	h.api.Stop()
	if dropped := h.fleet.droppedIDs(); len(dropped) != 0 {
		t.Fatalf("the node was disconnected over evidence it will only send again: %v", dropped)
	}
	if said := h.said.String(); !strings.Contains(said, "could not be applied") {
		t.Fatalf("the dropped evidence was not logged: %s", said)
	}
}

// A snapshot older than one the hub already applied from the same daemon
// changes nothing, and the hub says so in its log: a report the hub ignores
// must be visible to the operator reading why a topic did not move.
func TestReconnectLogsAStaleSnapshot(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	machine := &inventoryNode{}
	node := h.online("a node", machine)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	h.sandboxedTopicOn(node.record.ID, "top_marker", "applied after the stale report")
	if _, err := h.store.ApplyLifecycleReconcile(t.Context(), "top_vm", lifecycle.Reconcile{
		Daemon: "ins_reborn", Seq: 5, Evidence: lifecycle.EvidenceReady, Generation: 1,
	}); err != nil {
		t.Fatalf("apply the newer snapshot: %v", err)
	}
	before, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil || before.State != lifecycle.StateReady {
		t.Fatalf("precondition: %+v err %v", before.Record, err)
	}

	machine.mu.Lock()
	machine.answer = func(protocol.LifecycleQuery) protocol.LifecycleInventory {
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{
			TopicID: "top_vm", Daemon: "ins_reborn", Seq: 1,
			Evidence: protocol.LifecycleEvidenceStopped, Generation: 1,
		}, {
			// Applied after the stale report, so reaching stopped says the
			// pass has looked at both.
			TopicID: "top_marker", Daemon: "ins_reborn", Seq: 1,
			Evidence: protocol.LifecycleEvidenceStopped, Generation: 1,
		}}}
	}
	machine.mu.Unlock()
	h.api.NodeConnected(node.connected(), alreadyRegistered())
	awaitLifecycleState(t, h, "top_marker", lifecycle.StateStopped)
	h.api.Stop()

	after, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil || after.State != lifecycle.StateReady || after.Revision != before.Revision {
		t.Fatalf("a stale snapshot moved the record: %+v err %v", after.Record, err)
	}
	if said := h.said.String(); !strings.Contains(said, "ignored a stale reconciliation report") || !strings.Contains(said, "top_vm") {
		t.Fatalf("the stale snapshot was not logged: %s", said)
	}
}
