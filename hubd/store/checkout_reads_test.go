package store

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestCheckoutReadReleasesSurviveReplacementAndReopen(t *testing.T) {
	path := freshDatabase(t)
	s := openAt(t, path)
	ctx := t.Context()
	token, err := s.CreateEnrollmentToken(ctx, TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := s.Enroll(ctx, token.Token, protocol.EnrollRequest{Name: "checkout node", Platform: "linux/amd64", Token: "node-token"})
	if err != nil {
		t.Fatal(err)
	}
	node := enrolled.Node.ID
	state, err := s.CreateTopicLifecycle(ctx, Topic{ID: "topic", NodeID: node, ProjectID: testProject(t, s, "acme/api")}, "prepare", ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.HoldCheckoutRead(ctx, "topic", "prepare", node); err != nil {
			t.Fatal(err)
		}
	}
	assertPending := func(want ...string) {
		t.Helper()
		pending, err := s.PendingCheckoutReadReleases(ctx)
		if err != nil || len(pending) != len(want) {
			t.Fatalf("pending = %+v %v, want %v", pending, err, want)
		}
		for i, operation := range want {
			if pending[i].OperationID != operation || pending[i].NodeID != node {
				t.Fatalf("pending = %+v, want %v on %s", pending, want, node)
			}
		}
	}
	assertPending() // Accepted preparation remains held, regardless of connectivity.
	if _, err := s.ApplyLifecycleProgress(ctx, "topic", lifecycle.Progress{OperationID: "prepare", Generation: state.Generation, Daemon: "d1", Seq: 1, Status: lifecycle.StatusRunning}, "d1"); err != nil {
		t.Fatal(err)
	}
	assertPending() // Running preparation must not be reclaimed either.
	ready := makeReady(t, s, "topic", "prepare")
	assertPending("prepare")
	if _, err := s.IntendLifecycle(ctx, "topic", lifecycle.KindRecreate, "recreate", ready.Revision); err != nil {
		t.Fatal(err)
	}
	if err := s.HoldCheckoutRead(ctx, "topic", "recreate", node); err != nil {
		t.Fatal(err)
	}
	assertPending("prepare") // The old row survives the replacement of its operation.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path)
	assertPending("prepare")
	if err := s.ReleaseCheckoutRead(ctx, "prepare"); err != nil {
		t.Fatal(err)
	}
	assertPending()
	if _, err := s.AbandonLifecycleOperation(ctx, "topic", "recreate", lifecycle.Failure{Category: "configuration", Code: "bad", Message: "invalid config", At: Stamp(epoch)}); err != nil {
		t.Fatal(err)
	}
	assertPending("recreate")
	if forgotten, err := s.ForgetTopic(ctx, "topic", node); err != nil || !forgotten {
		t.Fatalf("forget topic = %v %v", forgotten, err)
	}
	// Topic cleanup ends all of its reads on the node. Removing operation
	// history is safe only because that cleanup is durably owed instead.
	assertPending()
	forgotten, err := s.UnfinishedForgets(ctx)
	if err != nil || len(forgotten) != 1 || forgotten[0].TopicID != "topic" || forgotten[0].NodeID != node {
		t.Fatalf("lost topic cleanup obligation: %+v %v", forgotten, err)
	}
}
