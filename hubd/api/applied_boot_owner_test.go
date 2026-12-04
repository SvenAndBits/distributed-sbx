package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"go.yaml.in/yaml/v4"
)

func TestReconnectUsesAppliedBootOwnerAfterFailedReplacementOrRelayMaintenance(t *testing.T) {
	for _, known := range []bool{true, false} {
		for _, latestKind := range []lifecycle.Kind{lifecycle.KindRestart, lifecycle.KindRearmRelay} {
			name := "known-build/" + string(latestKind)
			if !known {
				name = "unknown-build/" + string(latestKind)
			}
			t.Run(name, func(t *testing.T) {
				h := newHub(t, "")
				machine := &inventoryNode{}
				node := h.online("receipt owner node", machine)
				catalog, err := sandbox.DefaultCatalog()
				if err != nil {
					t.Fatal(err)
				}
				cfg, err := sandbox.Compose(nil, []byte("network: {}"), catalog)
				if err != nil {
					t.Fatal(err)
				}
				canonical, err := yaml.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				hash, err := sandbox.RuntimeConfigHash(canonical)
				if err != nil {
					t.Fatal(err)
				}
				stamp := &protocol.EffectiveSandboxConfig{YAML: canonical, RuntimeConfigHash: hash}
				created, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "receipt-topic", NodeID: node.record.ID, Name: "receipt", ProjectID: h.projectID(t, "acme/payments-api"), Repo: "acme/payments-api", Dir: "/work", ImageTag: fixtureCurrentImage}, "prepare-owner", store.ExecutionProfile{})
				if err != nil {
					t.Fatal(err)
				}
				pin := func(state store.LifecycleSnapshot, config *protocol.EffectiveSandboxConfig) {
					t.Helper()
					_, err := h.store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{TopicID: state.TopicID, OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationKind(state.Op.Kind), Repo: "acme/payments-api", Dir: "/work", EffectiveSandboxConfig: config, Relay: &protocol.RelayAuthority{Scheme: "http", Authority: "hub.local"}}, nil)
					if err != nil {
						t.Fatal(err)
					}
				}
				if known {
					pin(created, stamp)
				}
				ready, err := h.store.ApplyLifecycleProgress(t.Context(), created.TopicID, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
				if err != nil {
					t.Fatal(err)
				}
				if !known {
					boot, err := h.store.IntendLifecycle(t.Context(), created.TopicID, lifecycle.KindRestart, "runtime-owner", ready.Revision)
					if err != nil {
						t.Fatal(err)
					}
					pin(boot, stamp)
					ready, err = h.store.ApplyLifecycleProgress(t.Context(), created.TopicID, lifecycle.Progress{OperationID: boot.Op.ID, Generation: boot.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
					if err != nil {
						t.Fatal(err)
					}
				}
				applied, err := h.store.AppliedSandboxConfig(t.Context(), created.TopicID)
				if err != nil || applied == nil || applied.BuildKnown != known {
					t.Fatalf("runtime baseline = %+v, %v", applied, err)
				}
				latest, err := h.store.IntendLifecycle(t.Context(), created.TopicID, latestKind, "latest-operation", ready.Revision)
				if err != nil {
					t.Fatal(err)
				}
				status, evidence, retained := lifecycle.StatusSucceeded, protocol.LifecycleEvidenceReady, lifecycle.State("")
				var failure *lifecycle.Failure
				if latestKind == lifecycle.KindRestart {
					// Attempted replacement deliberately has the same configuration
					// hash. Receipt ownership must still distinguish its unproven
					// runtime from the previous successful boot's Applied stamp.
					pin(latest, stamp)
					status, evidence, retained = lifecycle.StatusFailed, protocol.LifecycleEvidenceStopped, lifecycle.StateStopped
					failure = &lifecycle.Failure{Category: "infrastructure", Code: "runtime_unproven", Message: "replacement runtime did not reach readiness", At: store.Stamp(time.Now().UTC()), Generation: latest.Generation}
				} else {
					pin(latest, nil)
				}
				if _, err := h.store.ApplyLifecycleProgress(t.Context(), created.TopicID, lifecycle.Progress{OperationID: latest.Op.ID, Generation: latest.Generation, Daemon: "daemon", Seq: 1, Status: status, Failure: failure, Retained: retained}, "daemon"); err != nil {
					t.Fatal(err)
				}
				var wireFailure *protocol.LifecycleFailure
				if failure != nil {
					at, err := time.Parse(time.RFC3339Nano, failure.At)
					if err != nil {
						t.Fatal(err)
					}
					wireFailure = &protocol.LifecycleFailure{Category: protocol.FailureInfrastructure, Code: failure.Code, Message: failure.Message, At: at, Generation: latest.Generation}
				}
				machine.mu.Lock()
				machine.answer = func(query protocol.LifecycleQuery) protocol.LifecycleInventory {
					return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: created.TopicID, Daemon: "ins_reborn", Seq: 1, OperationID: latest.Op.ID, Generation: latest.Generation, Outcome: protocol.OperationStatus(status), Failure: wireFailure, Evidence: evidence, Retained: protocol.LifecycleState(retained)}}}
				}
				machine.mu.Unlock()
				select {
				case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
				case <-t.Context().Done():
					t.Fatal(t.Context().Err())
				}
				queries := machine.asked()
				if len(queries) != 1 || len(queries[0].Topics) != 1 {
					t.Fatalf("settled inventory = %+v", queries)
				}
				topic := queries[0].Topics[0]
				if topic.ExpectedBootOperationID != applied.OperationID || topic.ExpectedBootOperationID == latest.Op.ID || topic.EffectiveSandboxConfig == nil || topic.EffectiveSandboxConfig.RuntimeConfigHash != hash {
					t.Fatalf("settled inventory borrowed latest operation's ownership: %+v", topic)
				}
				after, err := h.store.AppliedSandboxConfig(t.Context(), created.TopicID)
				if err != nil || after == nil || after.OperationID != applied.OperationID || after.BuildKnown != known {
					t.Fatalf("latest receipt advanced Applied = %+v, %v", after, err)
				}
				if latestKind == lifecycle.KindRestart {
					state, _, err := h.store.Lifecycle(t.Context(), created.TopicID)
					if err != nil || state.State == lifecycle.StateReady || state.Op.Status != lifecycle.StatusFailed {
						t.Fatalf("unproven replacement receipt became ready: %+v, %v", state, err)
					}
				}
			})
		}
	}
}

func TestReconnectByteBatchesConfirmSuccessfulAppliedBootOwners(t *testing.T) {
	h := newHub(t, "")
	machine := &inventoryNode{}
	node := h.online("batched receipt node", machine)
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := sandbox.Compose(nil, []byte("build: {dockerfile: Recipe}\nharnesses: [claude-code]\nenv: {vars: {PAD: '"+strings.Repeat("x", 60<<10)+"'}}\n"), catalog)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	recipe := &protocol.SandboxDockerfile{Path: "Recipe", Bytes: []byte("FROM alpine\n#" + strings.Repeat("y", 63<<10))}
	hash, err := sandbox.EffectiveRuntimeConfigHash(canonical, recipe)
	if err != nil {
		t.Fatal(err)
	}
	stamp := &protocol.EffectiveSandboxConfig{YAML: canonical, Dockerfile: recipe, RuntimeConfigHash: hash}
	const topicCount = 14 // Bounded documents together require more than one 2 MiB inventory batch.
	owners := make(map[string]string, topicCount)
	proofs := make(map[string]*protocol.CleanupAck, topicCount)
	for i := range topicCount {
		id := fmt.Sprintf("tpc_%016x", i+1)
		created, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: id, NodeID: node.record.ID, Name: id, ProjectID: h.projectID(t, "acme/payments-api"), Repo: "acme/payments-api", Dir: "/work"}, "prepare-"+id, store.ExecutionProfile{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{Project: projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "acme/payments-api"}, TopicID: id, OperationID: created.Op.ID, Kind: protocol.OperationPrepare, Generation: 1, Repo: "acme/payments-api", Dir: "/work", EffectiveSandboxConfig: stamp}, nil); err != nil {
			t.Fatal(err)
		}
		ready, err := h.store.ApplyLifecycleProgress(t.Context(), id, lifecycle.Progress{OperationID: created.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Profile: &lifecycle.Profile{Harnesses: []string{"claude-code"}}}, "daemon")
		if err != nil {
			t.Fatal(err)
		}
		recreate, err := h.store.IntendLifecycle(t.Context(), id, lifecycle.KindRecreate, "recreate-"+id, ready.Revision)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{Project: projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "acme/payments-api"}, TopicID: id, OperationID: recreate.Op.ID, Kind: protocol.OperationRecreate, Generation: recreate.Generation, Repo: "acme/payments-api", Dir: "/work", EffectiveSandboxConfig: stamp, Cleanup: recreate.RecreateCleanup}, nil); err != nil {
			t.Fatal(err)
		}
		owners[id] = recreate.Op.ID
		absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
		proofs[id] = &protocol.CleanupAck{TopicID: id, OperationID: recreate.Op.ID, Generation: 2, CompletedAt: time.Now().UTC(), Terminals: absent, VMs: absent, Snapshots: absent, Prepared: absent, Output: absent, Signing: absent, Sentinels: absent, Minted: absent, DockerWorking: absent, DockerVolumes: absent}
	}
	machine.mu.Lock()
	machine.answer = func(query protocol.LifecycleQuery) protocol.LifecycleInventory {
		answer := protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{}}
		for _, topic := range query.Topics {
			seq := topic.Generation // Initial custody is 1; recovered-generation confirmation is 2.
			answer.Reports = append(answer.Reports, protocol.LifecycleReconcileReport{TopicID: topic.TopicID, Daemon: "ins_reborn", Seq: seq, OperationID: owners[topic.TopicID], Generation: 2, Outcome: protocol.OperationSucceeded, Evidence: protocol.LifecycleEvidenceReady, Cleanup: proofs[topic.TopicID]})
		}
		return answer
	}
	machine.mu.Unlock()
	select {
	case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	initialBatches, confirmationBatches := 0, 0
	initialTopics, confirmedTopics := 0, 0
	for _, query := range machine.asked() {
		encoded, err := json.Marshal(query)
		if err != nil || len(encoded) > protocol.MaxSandboxCommandBytes {
			t.Fatalf("inventory batch size = %d, %v", len(encoded), err)
		}
		if len(query.Topics) == 0 {
			t.Fatal("empty inventory batch")
		}
		if query.Topics[0].Generation == 1 {
			initialBatches++
		} else {
			confirmationBatches++
		}
		for _, topic := range query.Topics {
			if topic.ExpectedBootOperationID != owners[topic.TopicID] || topic.EffectiveSandboxConfig == nil || topic.EffectiveSandboxConfig.RuntimeConfigHash != hash {
				t.Fatalf("batch lost successful boot ownership = %+v", topic)
			}
			switch topic.Generation {
			case 1:
				initialTopics++
			case 2:
				confirmedTopics++
				applied, err := h.store.AppliedSandboxConfig(t.Context(), topic.TopicID)
				if err != nil || applied == nil || applied.OperationID != topic.ExpectedBootOperationID || applied.ResourceGeneration != topic.Generation {
					t.Fatalf("confirmation did not use successful Applied = %+v, %v", applied, err)
				}
			default:
				t.Fatalf("unexpected inventory generation %d", topic.Generation)
			}
		}
	}
	if initialBatches < 2 || confirmationBatches < 2 || initialTopics != topicCount || confirmedTopics != topicCount {
		t.Fatalf("batches initial=%d confirmation=%d; topics initial=%d confirmation=%d", initialBatches, confirmationBatches, initialTopics, confirmedTopics)
	}
}
