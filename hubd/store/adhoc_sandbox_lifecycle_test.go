package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func TestAdhocSandboxLifecycleReadinessFleetAndCleanup(t *testing.T) {
	t.Parallel()
	f := newFleetSigningFixture(t)
	s, ctx := f.s, t.Context()
	const topic = "tpc_0123456789abcdef"
	snap, err := s.CreateTopicLifecycle(ctx, Topic{ID: topic, NodeID: f.authority.NodeID, Name: "admin"}, "adhoc-prepare", ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckEnvironmentReady(ctx, topic); !errors.Is(err, ErrEnvironmentNotReady) {
		t.Fatalf("unprepared sandbox permits launch: %v", err)
	}
	command := protocol.LifecycleCommand{TopicID: topic, OperationID: snap.Op.ID, Kind: protocol.OperationPrepare, Generation: snap.Generation}
	for _, field := range []string{"dir", "source", "repo", "project"} {
		unsafe := command
		switch field {
		case "dir":
			unsafe.Dir = "/home/operator"
		case "source":
			unsafe.Source = &protocol.RepositorySource{}
		case "repo":
			unsafe.Repo = "owner/repo"
		case "project":
			unsafe.Project.Namespace = "owner/repo"
		}
		if _, err := s.PinLifecycleCommand(ctx, unsafe, nil); err == nil {
			t.Fatalf("pinned unsafe projectless command: %+v", unsafe)
		}
	}
	if _, err := s.PinLifecycleCommand(ctx, command, []protocol.RelayLeaseDeclaration{{Key: "admin", Subdomain: "admin", Port: 8080}}); err != nil {
		t.Fatal(err)
	}
	authority := FleetAuthority{TopicID: topic, NodeID: f.authority.NodeID, Generation: snap.Generation, Binding: sshkeys.Binding{OperationID: snap.Op.ID, Generation: snap.Generation, Epoch: 1, BootID: "adhoc-boot"}}
	if err := s.ValidateFleetAuthority(ctx, authority); !errors.Is(err, ErrSSHBinding) {
		t.Fatalf("unapplied boot authority = %v", err)
	}
	if _, err := s.AcknowledgeTopicSSH(ctx, authority.NodeID, topic, authority.Binding); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateFleetAuthority(ctx, authority); err != nil {
		t.Fatalf("ad-hoc applied Fleet authority = %v", err)
	}
	ready, err := s.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: snap.Op.ID, Generation: snap.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckEnvironmentReady(ctx, topic); err != nil {
		t.Fatalf("prepared sandbox environment not ready: %v", err)
	}
	if _, err := s.ReplaceTopicVault(ctx, topic, 0, vault.Selection{Enabled: true}); !errors.Is(err, ErrVaultInvalid) {
		t.Fatalf("ad-hoc cloud approvals accepted: %v", err)
	}
	if _, err := s.ForgetTopic(ctx, topic, authority.NodeID); err != nil {
		t.Fatal(err)
	}
	forgotten, err := s.Forget(ctx, topic)
	if err != nil || forgotten.GoldenContext != nil {
		t.Fatalf("ad-hoc golden cleanup = %+v, %v", forgotten, err)
	}
	if forgotten.Generation != ready.Generation || forgotten.OperationID == "" {
		t.Fatalf("ad-hoc cleanup custody = %+v", forgotten)
	}
	assertCleanupGenerations(t, forgotten.Manifest, topic, []uint64{ready.Generation})
}

func TestAdhocSandboxDeletionRetainsRecreateCleanup(t *testing.T) {
	t.Parallel()
	for _, supersede := range []bool{false, true} {
		t.Run(map[bool]string{false: "recreate", true: "deferred"}[supersede], func(t *testing.T) {
			s, _ := open(t)
			ctx := t.Context()
			const topic = "adhoc-recreate-delete"
			nodeID := enrol(t, s, "executor").Node.ID
			if _, err := s.CreateTopicLifecycle(ctx, Topic{ID: topic, NodeID: nodeID, Name: "admin"}, "prepare", ExecutionProfile{}); err != nil {
				t.Fatal(err)
			}
			ready := makeReady(t, s, topic, "prepare")
			accepted, err := s.IntendLifecycle(ctx, topic, lifecycle.KindRecreate, "recreate", ready.Revision)
			if err != nil {
				t.Fatal(err)
			}
			reloaded, found, err := s.Lifecycle(ctx, topic)
			if err != nil || !found || !reflect.DeepEqual(reloaded.RecreateCleanup, accepted.RecreateCleanup) {
				t.Fatalf("stored recreate cleanup = %+v, found %v, err %v", reloaded.RecreateCleanup, found, err)
			}
			assertNoTerminalCustody := func(resources protocol.TopicResources) {
				t.Helper()
				if resources.Terminals != nil {
					t.Fatalf("sandbox terminal custody = %+v", resources)
				}
			}
			assertNoTerminalCustody(reloaded.RecreateCleanup)
			if supersede {
				if _, err := s.IntendLifecycle(ctx, topic, lifecycle.KindSuspend, "stop", accepted.Revision); err != nil {
					t.Fatal(err)
				}
				deferred, err := deferredSandboxCleanup(ctx, s.readers, topic)
				if err != nil {
					t.Fatal(err)
				}
				assertNoTerminalCustody(deferred)
			}
			storage, err := s.TopicSandboxStorage(ctx, topic)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ForgetTopic(ctx, topic, nodeID); err != nil {
				t.Fatal(err)
			}
			forgotten, err := s.Forget(ctx, topic)
			if err != nil || forgotten.Generation != accepted.Generation || forgotten.GoldenContext != nil {
				t.Fatalf("cleanup custody = %+v, %v", forgotten, err)
			}
			assertCleanupGenerations(t, forgotten.Manifest, topic, []uint64{1, 2})
			assertNoTerminalCustody(forgotten.Manifest)
			if !reflect.DeepEqual(forgotten.Manifest.DockerVolumes, []string{storage.VolumeIdentity}) {
				t.Fatalf("retained volume cleanup = %+v", forgotten.Manifest)
			}
		})
	}
}

func TestAdhocSandboxHealthTracksConfigGeneration(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	const topic = "adhoc-health"
	if _, err := s.CreateTopicLifecycle(ctx, Topic{ID: topic, NodeID: "nod_1", Name: "admin"}, "prepare", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	readPending := func() bool {
		t.Helper()
		records, err := s.LifecycleRecords(ctx)
		if err != nil {
			t.Fatal(err)
		}
		facts, err := s.SandboxHealthFacts(ctx, records)
		if err != nil {
			t.Fatal(err)
		}
		return facts[topic].ConfigPending
	}
	if readPending() {
		t.Fatal("unsaved config is pending")
	}
	cfg, err := s.PutAdhocSandboxConfig(ctx, AdhocSandboxConfig{YAML: "cpus: 3\n"})
	if err != nil {
		t.Fatal(err)
	}
	if !readPending() {
		t.Fatal("ad-hoc runtime edit missing from health")
	}
	if err := s.RecordTopicNetworkApplied(ctx, topic, protocol.TopicNetworkApplied{Generation: cfg.Generation, EnvironmentGeneration: 1, FleetAllow: []string{}}); err != nil {
		t.Fatal(err)
	}
	if readPending() {
		t.Fatal("applied ad-hoc config remains pending")
	}
	if _, err := s.DeleteAdhocSandboxConfig(ctx, cfg.Generation); err != nil {
		t.Fatal(err)
	}
	if !readPending() {
		t.Fatal("config deletion did not require Restart")
	}
}
