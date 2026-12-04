package store

import (
	"errors"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"golang.org/x/crypto/ssh"
)

func TestFleetTopicMachinesRequireShareEligibilityAndOwner(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	snapshot, settings, nodeID := fleetFixture(t, s)
	otherNode := enrol(t, s, "ineligible executor").Node.ID
	for _, topicID := range []string{"first", "second"} {
		if _, err := createTestTopic(ctx, s, Topic{ID: topicID, NodeID: nodeID, Name: topicID}); err != nil {
			t.Fatal(err)
		}
		machines, err := s.TopicFleetMachines(ctx, nodeID, topicID)
		if err != nil || len(machines) != 0 {
			t.Fatalf("missing share: %+v %v", machines, err)
		}
		var writeErr error
		snapshot, writeErr = s.SetTopicFleetShare(ctx, snapshot.Revision, topicID, snapshot.Machines[0].ID, FleetAllow)
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		machines, err = s.TopicFleetMachines(ctx, nodeID, topicID)
		if err != nil || len(machines) != 1 {
			t.Fatalf("eligible share: %+v %v", machines, err)
		}
		if _, err := s.TopicFleetMachines(ctx, otherNode, topicID); !errors.Is(err, ErrFleetTopicAccess) {
			t.Fatalf("borrowed topic: %v", err)
		}
	}
	createUserTopic(t, s, otherNode, "other")
	snapshot, err := s.SetTopicFleetShare(ctx, snapshot.Revision, "other", snapshot.Machines[0].ID, FleetAllow)
	if err != nil {
		t.Fatal(err)
	}
	if machines, err := s.TopicFleetMachines(ctx, otherNode, "other"); err != nil || len(machines) != 0 {
		t.Fatalf("share granted node eligibility: %+v %v", machines, err)
	}
	machineID := snapshot.Machines[0].ID
	snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "first", machineID, FleetDeny)
	if err != nil {
		t.Fatal(err)
	}
	if machines, err := s.TopicFleetMachines(ctx, nodeID, "first"); err != nil || len(machines) != 0 {
		t.Fatalf("deny share: %+v %v", machines, err)
	}
	settings.NodeIDs = nil
	if _, err := s.SaveFleetMachine(ctx, snapshot.Revision, machineID, settings); err != nil {
		t.Fatal(err)
	}
	if machines, err := s.TopicFleetMachines(ctx, nodeID, "second"); err != nil || len(machines) != 0 {
		t.Fatalf("removed eligibility: %+v %v", machines, err)
	}
	yes := true
	if _, err := s.SetTopicView(ctx, nodeID, "first", TopicViewPatch{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TopicFleetMachines(ctx, nodeID, "first"); !errors.Is(err, ErrFleetTopicAccess) {
		t.Fatalf("archived topic: %v", err)
	}
}

func TestFleetMachineEditAndRemovalScope(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	snapshot, settings, nodeID := fleetFixture(t, s)
	firstID := snapshot.Machines[0].ID
	settings.Name = "second"
	snapshot, err := s.SaveFleetMachine(ctx, snapshot.Revision, "", settings)
	if err != nil {
		t.Fatal(err)
	}
	secondID := snapshot.Machines[1].ID
	createUserTopic(t, s, nodeID, "topic")
	for _, id := range []string{firstID, secondID} {
		snapshot, err = s.SetTopicFleetShare(ctx, snapshot.Revision, "topic", id, FleetApproval)
		if err != nil {
			t.Fatal(err)
		}
		fleetAccessFixture(t, s, "topic", id, nodeID)
	}
	settings.Name = "edited"
	snapshot, err = s.SaveFleetMachine(ctx, snapshot.Revision, firstID, settings)
	if err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic", firstID, 0, 0)
	assertFleetAccess(t, s, "topic", secondID, 1, 1)
	if _, err := s.DeleteFleetMachine(ctx, snapshot.Revision, secondID); err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic", secondID, 0, 0)
	_, shares, err := s.TopicFleetShares(ctx, "topic")
	if err != nil || len(shares) != 1 || shares[0].MachineID != firstID {
		t.Fatalf("machine removal scope: %+v %v", shares, err)
	}
}

func TestFleetRejectsHostCertificates(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	snapshot, settings, _ := fleetFixture(t, s)
	signer, err := ssh.ParsePrivateKey(sshTestMaterial(t))
	if err != nil {
		t.Fatal(err)
	}
	certificate := &ssh.Certificate{Key: signer.PublicKey(), CertType: ssh.HostCert, SignatureKey: signer.PublicKey(), Signature: &ssh.Signature{Format: ssh.KeyAlgoED25519, Blob: make([]byte, 64)}}
	settings.HostKey = string(ssh.MarshalAuthorizedKey(certificate))
	if _, err := s.SaveFleetMachine(t.Context(), snapshot.Revision, snapshot.Machines[0].ID, settings); err == nil {
		t.Fatal("host certificate accepted")
	}
}

func TestFleetEverySandboxOperationClearsApprovalsNotShares(t *testing.T) {
	t.Parallel()
	for _, kind := range []lifecycle.Kind{lifecycle.KindRestart, lifecycle.KindRecreate, lifecycle.KindSuspend, lifecycle.KindActivate, lifecycle.KindDeleteDockerData, lifecycle.KindForceStop, lifecycle.KindRearmRelay} {
		t.Run(string(kind), func(t *testing.T) {
			s, _ := open(t)
			ctx := t.Context()
			snapshot, _, nodeID := fleetFixture(t, s)
			machineID := snapshot.Machines[0].ID
			created, err := s.CreateTopicLifecycle(ctx, Topic{ID: "topic", NodeID: nodeID, Name: "topic", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api"}, "op", ExecutionProfile{})
			if err != nil {
				t.Fatal(err)
			}
			ready := makeReady(t, s, created.TopicID, "op")
			if _, err := s.SetTopicFleetShare(ctx, snapshot.Revision, "topic", machineID, FleetApproval); err != nil {
				t.Fatal(err)
			}
			fleetAccessFixture(t, s, "topic", machineID, nodeID)
			if _, err := s.IntendLifecycle(ctx, "topic", kind, "next-op", ready.Revision); err != nil {
				t.Fatal(err)
			}
			assertFleetAccess(t, s, "topic", machineID, 0, 0)
			_, shares, err := s.TopicFleetShares(ctx, "topic")
			if err != nil || len(shares) != 1 {
				t.Fatalf("operation removed shares: %+v %v", shares, err)
			}
		})
	}
}

func TestFleetStopSuspendReportsPreserveApprovals(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	snapshot, _, nodeID := fleetFixture(t, s)
	machineID := snapshot.Machines[0].ID
	created, err := s.CreateTopicLifecycle(ctx, Topic{ID: "topic", NodeID: nodeID, Name: "topic", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api"}, "op", ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	makeReady(t, s, created.TopicID, "op")
	if _, err := s.SetTopicFleetShare(ctx, snapshot.Revision, "topic", machineID, FleetApproval); err != nil {
		t.Fatal(err)
	}
	fleetAccessFixture(t, s, "topic", machineID, nodeID)
	yes := true
	if _, err := s.SetTopicView(ctx, nodeID, "topic", TopicViewPatch{Stopped: &yes}); err != nil {
		t.Fatal(err)
	}
	// Exercise the same transactional state-write seam used by progress and
	// reconnect reports; disk-cleanup proofs are covered by sandbox storage tests.
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	row, err := s.lifecycleRow(ctx, tx, "topic")
	if err != nil {
		t.Fatal(err)
	}
	if row.Op == nil || row.Op.Kind != lifecycle.KindSuspend {
		t.Fatal("Stop did not accept suspend")
	}
	next := row.Record
	next.State, next.Op.Status = lifecycle.StateStopped, lifecycle.StatusSucceeded
	if err := s.updateLifecycle(ctx, tx, "topic", next); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertFleetAccess(t, s, "topic", machineID, 1, 1)
}
