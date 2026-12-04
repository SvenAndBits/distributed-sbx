package api

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestAdhocSandboxBootRepositoryUsesSSHWhenCommandWasReplaced(t *testing.T) {
	s := storetest.Open(t, storetest.WithCipher(internalTestCipher(t)))
	ctx := t.Context()
	topic := store.Topic{ID: "adhoc", NodeID: "node", Name: "admin"}
	snap, err := s.CreateTopicLifecycle(ctx, topic, "prepare", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	ssh, err := s.TopicSSHState(ctx, topic.ID)
	if err != nil || ssh.Pending == nil {
		t.Fatalf("pending SSH = %+v, %v", ssh, err)
	}
	binding := ssh.Pending.Binding
	binding.BootID = "actual-boot"
	if _, err := s.AcknowledgeTopicSSH(ctx, topic.NodeID, topic.ID, binding); err != nil {
		t.Fatal(err)
	}
	ready, err := s.ApplyLifecycleProgress(ctx, topic.ID, lifecycle.Progress{OperationID: snap.Op.ID, Generation: snap.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.IntendLifecycle(ctx, topic.ID, lifecycle.KindSuspend, "suspend", ready.Revision); err != nil {
		t.Fatal(err)
	}
	// A boot's SSH application survives replacement of its operation row.
	a := &API{Store: s}
	project, source, err := a.bootRepository(ctx, topic, snap.Generation, snap.Op.ID, nil)
	if err != nil || project != (protocol.ProjectDescriptor{}) || source != nil {
		t.Fatalf("ad-hoc retained boot repository = %+v, %+v, %v", project, source, err)
	}
}
