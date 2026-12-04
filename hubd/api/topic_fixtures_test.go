package api_test

import (
	"context"
	"net/http"
	"net/url"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// createTopic asks for one and answers with what the hub committed. A
// project-backed topic is accepted, an ad-hoc one created.
func (h *hub) createTopic(body map[string]any) protocol.TopicCreateAccepted {
	h.t.Helper()

	if body["projectId"] == nil || body["projectId"] == int64(0) || body["projectId"] == 0 {
		var topic protocol.Topic
		h.call(http.MethodPost, "/api/topics", body, http.StatusCreated, &topic)

		return protocol.TopicCreateAccepted{Topic: topic}
	}

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &accepted)

	return accepted
}

// settle reports an operation of a topic as finished, the way its node does.
func (h *hub) settle(nodeID, topicID, opID string, generation uint64) {
	h.t.Helper()

	if code := postLifecycleReport(h.t, h.reports(nodeID), protocol.LifecycleProgressReport{
		TopicID: topicID, OperationID: opID, Generation: generation, Daemon: "ins_" + nodeID,
		Seq: reportSequence.Add(1), Status: protocol.OperationSucceeded,
	}); code != http.StatusNoContent {
		h.t.Fatalf("settle %s: status %d", opID, code)
	}
}

func (h *hub) sandboxedTopicOn(node, id, name string) {
	h.t.Helper()

	h.sandboxedTopicPinnedTo(node, id, name, fixtureCurrentImage)
}

// sandboxedTopicPinnedTo is the same fixture with the image pin named: an
// empty tag is a project that declares an image or a build of its own, which
// has no default-image version to be held to.
func (h *hub) sandboxedTopicPinnedTo(node, id, name, imageTag string) {
	h.t.Helper()

	projectID := h.projectID(h.t, "acme/payments-api")
	if err := h.store.RecordUpstreamID(h.t.Context(), projectID, 71); err != nil {
		h.t.Fatal(err)
	}
	// The production shape: a sandboxed topic is created with its durable
	// lifecycle record, and this fixture settles the seed preparation to
	// ready so the topic behaves like one whose VM was built.
	opID := "opn_seed_" + id
	if _, err := h.store.CreateTopicLifecycle(h.t.Context(), store.Topic{
		ID: id, NodeID: node, Name: name, ProjectID: h.projectID(h.t, "acme/payments-api"), Repo: "acme/payments-api",
		Dir: "/srv/work/" + id, NameSource: store.NameUser,
		ImageTag: imageTag,
	}, opID, store.ExecutionProfile{}); err != nil {
		h.t.Fatalf("create sandboxed topic %s: %v", id, err)
	}
	// A prepared sandbox carries its previously verified upstream identity and
	// clone endpoints, even when hub metadata credentials are no longer linked.
	project, err := h.store.Project(h.t.Context(), projectID)
	if err != nil {
		h.t.Fatal(err)
	}
	instance, err := url.Parse(project.Instance)
	if err != nil {
		h.t.Fatal(err)
	}
	source := protocol.RepositorySource{SSHCloneURL: "ssh://git@" + instance.Host + "/" + project.Namespace + ".git", HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git"}
	if _, err := h.store.InitializeTopicRepositorySource(h.t.Context(), id, node, project, source); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.store.ApplyLifecycleProgress(h.t.Context(), id, lifecycle.Progress{
		OperationID: opID, Generation: 1, Daemon: "ins_" + node, Seq: 1,
		Status: lifecycle.StatusSucceeded,
	}, "ins_"+node); err != nil {
		h.t.Fatalf("settle sandboxed topic %s to ready: %v", id, err)
	}
}

// scanned is a barrier on the drain's lifecycle delivery pass. The pass walks
// pending operations in creation order, so a barrier topic created now, on a
// machine of its own, receiving its prepare command is proof that a pass got
// past every operation created before it.
func (h *hub) scanned(name string) {
	h.t.Helper()

	machine := &inventoryNode{}
	node := h.online("the barrier machine for "+name, machine)
	// The create kicks the drain itself.
	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"requestId": "req_barrier_" + name, "nodeId": node.record.ID,
	}, http.StatusAccepted, &accepted)
	h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, machine.caught)
}

// createTestTopic records a topic the way every topic is recorded — with its
// lifecycle and initial prepare operation — and answers the stored row.
func createTestTopic(ctx context.Context, s *store.Store, topic store.Topic) (store.Topic, error) {
	created, err := s.CreateTopicLifecycle(ctx, topic, store.NewID("opn"), store.ExecutionProfile{})
	if err != nil {
		return store.Topic{}, err
	}
	found, _, err := s.FindTopic(ctx, created.TopicID)
	return found, err
}
