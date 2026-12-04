package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"go.yaml.in/yaml/v4"
)

func TestAProjectTopicRecordsAndDispatchesItsPlacement(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	catcher := &commandCatcher{}
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "charge policy", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topic := accepted.Topic

	if topic.ID == "" || topic.Name != "charge policy" || topic.Repo != "acme/payments-api" {
		t.Fatalf("created %+v", topic)
	}

	// And where its work starts, which it settles now.
	if topic.Dir != "/srv/projects/payments-api" {
		t.Errorf("dir = %q, want where the operator said the work starts", topic.Dir)
	}

	waitFor(t, "the preparation command to reach the node", func() bool {
		return len(catcher.caught()) == 1
	})
	if command := catcher.caught()[0]; command.Dir != topic.Dir {
		t.Errorf("lifecycle dir = %q, want the topic placement %q", command.Dir, topic.Dir)
	}

	// And it is in the list.
	view := h.overview().Topics
	if len(view) != 1 || view[0].Topic.Name != "charge policy" {
		t.Fatalf("topics = %+v", view)
	}
}

func TestTopicCreationRecoversAnExactCommittedRequest(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing())
	body := map[string]any{
		"requestId": "req_lost_response", "nodeId": node.record.ID, "name": "charge policy",
		"projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api",
	}
	var first, recovered protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &first)
	if renamed, err := h.store.RenameTopic(t.Context(), first.Topic.ID, "renamed after commit", store.NameUser); err != nil || !renamed {
		t.Fatalf("rename committed topic: renamed %v, err %v", renamed, err)
	}
	h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &recovered)

	if first.Topic.ID == "" || recovered.Topic.ID != first.Topic.ID ||
		recovered.Topic.Name != "renamed after commit" ||
		recovered.Lifecycle.TopicID != first.Lifecycle.TopicID ||
		recovered.Lifecycle.Operation == nil || first.Lifecycle.Operation == nil ||
		recovered.Lifecycle.Operation.ID != first.Lifecycle.Operation.ID {
		t.Fatalf("first = %+v, recovered = %+v", first, recovered)
	}
	if topics := h.overview().Topics; len(topics) != 1 {
		t.Fatalf("topics after exact retry = %+v, want one", topics)
	}
}

// A retry of a create that already committed answers with the topic it
// committed, even when the registry cannot be asked any more: the version was
// settled when the topic was made, and a lost response must not turn into a
// refusal for a topic that exists.
func TestTopicCreationRecoversACommittedRequestWithoutTheRegistry(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing())
	body := map[string]any{
		"requestId": "req_registry_gone", "nodeId": node.record.ID, "name": "charge policy",
		"projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api",
	}
	var first protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &first)
	if first.Lifecycle.ImageTag != fixtureCurrentImage {
		t.Fatalf("image tag = %q, want the current version", first.Lifecycle.ImageTag)
	}

	// The registry is gone and nothing is cached: a fresh hub over the same
	// database is the retry that arrives after a restart. The first hub stops
	// first: its drain still writes after the 202, and a write from a second
	// store on the same file fails a read-then-write transaction with
	// SQLITE_BUSY instead of waiting.
	restarted := h.reopen()
	restarted.api.RegistryOrigins = sandboxImageOrigins("http://127.0.0.1:1")

	var recovered protocol.TopicCreateAccepted
	restarted.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &recovered)
	if recovered.Topic.ID != first.Topic.ID || recovered.Lifecycle.ImageTag != first.Lifecycle.ImageTag {
		t.Fatalf("first = %+v, recovered = %+v", first, recovered)
	}
	if topics := restarted.overview().Topics; len(topics) != 1 {
		t.Fatalf("topics after the retry = %+v, want one", topics)
	}
}

func TestTopicCreationRejectsARequestIDReusedForDifferentInput(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing())
	body := map[string]any{
		"requestId": "req_reused", "nodeId": node.record.ID, "name": "first",
		"projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api",
	}
	var first protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &first)
	if renamed, err := h.store.RenameTopic(t.Context(), first.Topic.ID, "different", store.NameUser); err != nil || !renamed {
		t.Fatalf("rename committed topic: renamed %v, err %v", renamed, err)
	}
	body["name"] = "different"
	var problem struct {
		Error string `json:"error"`
	}
	h.call(http.MethodPost, "/api/topics", body, http.StatusConflict, &problem)
	if !strings.Contains(problem.Error, "request req_reused was already used") {
		t.Fatalf("conflict = %q", problem.Error)
	}
	if topics := h.overview().Topics; len(topics) != 1 || topics[0].Topic.ID != first.Topic.ID ||
		topics[0].Topic.Name != "different" {
		t.Fatalf("topics after conflicting retry = %+v", topics)
	}
}

func TestATopicNeedsANodeAndARealRepository(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing()).record.ID

	for _, body := range []map[string]any{
		{"requestId": "", "nodeId": node, "dir": "/srv/work"},
		{"name": "nowhere to run"},
		{"nodeId": node, "dir": "/srv/work", "projectId": "payments-api"},
		{"nodeId": node, "dir": "/srv/work", "projectId": -1},
		// An ad-hoc sandbox accepts no host directory.
		{"nodeId": node, "name": "nowhere in particular", "dir": "   "},
		{"nodeId": node, "dir": "/srv/work"},
	} {
		h.call(http.MethodPost, "/api/topics", body, http.StatusBadRequest, nil)
	}
}

func TestATopicIsRenamedOnTheHubAlone(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing())
	h.topicOn(node.record.ID, "top_1", "typed in a hurry")

	h.call(http.MethodPatch, "/api/topics/top_1",
		map[string]any{"name": "named properly"}, http.StatusNoContent, nil)

	if view := h.overview().Topics; len(view) != 1 || view[0].Topic.Name != "named properly" {
		t.Fatalf("topics = %+v", view)
	}

	h.call(http.MethodPatch, "/api/topics/top_1", map[string]any{"name": ""},
		http.StatusBadRequest, nil)
	h.call(http.MethodPatch, "/api/topics/top_nope", map[string]any{"name": "anything"},
		http.StatusNotFound, nil)
}

// Deleting a topic ends the work under it, and only that: one exact cleanup
// command to the machine, naming only the deleted topic.
func TestDeletingATopicEndsTheWorkUnderIt(t *testing.T) {
	t.Parallel()

	kit := &machine{}

	h := newHub(t, "")
	node := h.online("a node", kit)
	h.topicOn(node.record.ID, "top_doomed", "over now")
	h.topicOn(node.record.ID, "top_other", "still going")

	h.call(http.MethodDelete, "/api/topics/top_doomed", nil, http.StatusNoContent, nil)

	// Asked while the operator waited, because the machine was right there.
	if asked := kit.tags(); !slices.Equal(asked, []string{"top_doomed"}) {
		t.Errorf("the node was asked to forget %v, want just the deleted topic", asked)
	}
	assertCapturedCleanup(t, kit, "top_doomed")

	// And the other one is untouched: a delete reaches exactly the tag it names.
	view := h.overview().Topics
	if len(view) != 1 || view[0].Topic.ID != "top_other" {
		t.Fatalf("topics = %+v, want only the one that was not deleted", view)
	}

	// Nothing is left to do about it either.
	pending, err := h.store.PendingForgets(t.Context(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read the backlog: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("backlog = %+v, want nothing waiting", pending)
	}
}

func TestDeletingAProjectTopicUsesOneDurableAggregateCleanup(t *testing.T) {
	t.Parallel()

	kit := &machine{}
	h := newHub(t, "")
	node := h.online("a sandbox node", kit)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	h.call(http.MethodDelete, "/api/topics/top_vm", nil, http.StatusNoContent, nil)

	commands := kit.cleanupCommands()
	if len(commands) != 1 {
		t.Fatalf("cleanup commands = %+v, want one aggregate command", commands)
	}
	command := commands[0]
	if command.TopicID != "top_vm" || command.OperationID == "" || command.Generation != 1 {
		t.Fatalf("cleanup command identity = %+v", command)
	}
	want := protocol.TopicResources{
		VMs: []string{"distributed-topic-top_vm-g1"}, Snapshots: []string{"distributed-topic-top_vm-g1"},
		DockerWorking: []string{protocol.DockerWorkingResourceIdentity("top_vm", 1)}, DockerVolumes: []string{protocol.DockerVolumeResourceIdentity("top_vm", 1)},
		Prepared: []string{"top_vm-g1"}, Output: []string{"top_vm-g1"}, Signing: []string{"top_vm-g1"},
		Sentinels: []string{"top_vm-g1"}, Minted: []string{"top_vm-g1"},
	}
	if !reflect.DeepEqual(command.Resources, want) {
		t.Fatalf("cleanup manifest = %+v, want %+v", command.Resources, want)
	}
	if pending, err := h.store.UnfinishedForgets(t.Context()); err != nil || len(pending) != 0 {
		t.Fatalf("unfinished cleanup = %+v, err %v", pending, err)
	}
}

func TestAggregateCleanupRetriesTheSameOperationAfterAnUncertainResponse(t *testing.T) {
	t.Parallel()

	kit := &machine{loseCleanup: true}
	h := newHub(t, "")
	node := h.online("an uncertain sandbox node", kit)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	h.call(http.MethodDelete, "/api/topics/top_vm", nil, http.StatusNoContent, nil)
	failed, err := h.store.Forget(t.Context(), "top_vm")
	if err != nil || failed.Attempts != 1 {
		t.Fatalf("first uncertain attempt = %+v, err %v", failed, err)
	}
	h.clock(time.Now().Add(api.ForgetRetry + time.Minute))
	h.overview()
	waitFor(t, "the aggregate cleanup retry to settle", func() bool {
		pending, readErr := h.store.UnfinishedForgets(t.Context())
		if readErr != nil {
			t.Fatalf("read cleanup backlog: %v", readErr)
		}
		return len(pending) == 0
	})

	commands := kit.cleanupCommands()
	if len(commands) != 2 {
		t.Fatalf("cleanup commands = %+v, want original and retry", commands)
	}
	if !reflect.DeepEqual(commands[0], commands[1]) {
		t.Fatalf("cleanup retry changed durable command: first %+v retry %+v", commands[0], commands[1])
	}
}

func TestAggregateCleanupFailureMatrixStaysPendingUntilAnExactRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted bool
		result  func(*protocol.CleanupAck) protocol.CleanupResult
	}{
		{name: "vms", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.VMs }},
		{name: "snapshots", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.Snapshots }},
		{name: "prepared", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.Prepared }},
		{name: "output", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.Output }},
		{name: "signing", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.Signing }},
		{name: "sentinels", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.Sentinels }},
		{name: "minted", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.Minted }},
		{name: "docker working", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.DockerWorking }},
		{name: "docker volumes", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.DockerVolumes }},
		{name: "unknown inventory"},
		{name: "manager unavailable", trusted: true, result: func(ack *protocol.CleanupAck) protocol.CleanupResult { return ack.VMs }},
		{name: "acknowledgement identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kit := &machine{cleanupFailure: tc.name, cleanupFailures: 1}
			h := newHub(t, "")
			record := h.online("a cleanup matrix node", kit)
			h.sandboxedTopicOn(record.record.ID, "top_matrix", "sandboxed work")

			h.call(http.MethodDelete, "/api/topics/top_matrix", nil, http.StatusNoContent, nil)
			failed, err := h.store.Forget(t.Context(), "top_matrix")
			if err != nil {
				t.Fatalf("read failed cleanup: %v", err)
			}
			if failed.Attempts != 1 || failed.GaveUp {
				t.Fatalf("failed errand = %+v, want one pending attempt", failed)
			}
			if tc.trusted {
				if failed.Results == nil {
					t.Fatal("trusted typed cleanup result was not persisted")
				}
				result := tc.result(failed.Results)
				if result.Outcome != protocol.CleanupFailed || result.Code == "" || len(result.Leftovers) == 0 {
					t.Fatalf("typed category failure = %+v", result)
				}
			} else if failed.Results != nil {
				t.Fatalf("untrusted acknowledgement was persisted: %+v", failed.Results)
			}

			h.clock(time.Now().Add(api.ForgetRetry + time.Minute))
			h.overview()
			waitFor(t, "the exact cleanup retry to settle", func() bool {
				pending, readErr := h.store.UnfinishedForgets(t.Context())
				if readErr != nil {
					t.Fatalf("read cleanup backlog: %v", readErr)
				}
				return len(pending) == 0
			})
			commands := kit.cleanupCommands()
			if len(commands) != 2 || !reflect.DeepEqual(commands[0], commands[1]) {
				t.Fatalf("cleanup retry changed durable identity: %+v", commands)
			}
		})
	}
}

func TestAwayProjectCleanupUsesTheAggregateCommandWhenTheNodeReturns(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	record := h.enroll("an away sandbox node")
	h.sandboxedTopicOn(record.ID, "top_vm", "sandboxed work")
	h.call(http.MethodDelete, "/api/topics/top_vm", nil, http.StatusNoContent, nil)

	kit := &machine{}
	h.connect(record, kit)
	h.overview()
	waitFor(t, "the returned node to acknowledge aggregate cleanup", func() bool {
		return len(kit.cleanupCommands()) == 1
	})
	command := kit.cleanupCommands()[0]
	if command.OperationID == "" || command.Generation != 1 || command.TopicID != "top_vm" {
		t.Fatalf("away cleanup command = %+v", command)
	}
	waitFor(t, "the away cleanup errand to settle", func() bool {
		pending, err := h.store.UnfinishedForgets(t.Context())
		if err != nil {
			t.Fatalf("read cleanup backlog: %v", err)
		}
		return len(pending) == 0
	})
}

func TestPartialAggregateCleanupPersistsTypedLeftoversUntilAcknowledged(t *testing.T) {
	t.Parallel()

	kit := &machine{partialCleanup: true}
	h := newHub(t, "")
	node := h.online("a blocked sandbox node", kit)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	h.call(http.MethodDelete, "/api/topics/top_vm", nil, http.StatusNoContent, nil)
	failed, err := h.store.Forget(t.Context(), "top_vm")
	if err != nil || failed.Results == nil || failed.Results.VMs.Outcome != protocol.CleanupFailed ||
		!slices.Equal(failed.Results.VMs.Leftovers, []string{"distributed-topic-top_vm-g1"}) {
		t.Fatalf("partial cleanup = %+v, err %v", failed, err)
	}

	h.clock(time.Now().Add(api.ForgetPatience + time.Minute))
	waitFor(t, "the partial cleanup to become a persistent alert", func() bool {
		h.overview()
		ending, readErr := h.store.UnfinishedForgets(t.Context())
		if readErr != nil {
			t.Fatalf("read cleanup alerts: %v", readErr)
		}
		return len(ending) == 1 && ending[0].GaveUp
	})

	h.call(http.MethodDelete, "/api/ending/"+node.record.ID, nil, http.StatusNoContent, nil)
	if ending, err := h.store.UnfinishedForgets(t.Context()); err != nil || len(ending) != 0 {
		t.Fatalf("acknowledged cleanup alert = %+v, err %v", ending, err)
	}
}

func TestRuntimeUnavailableCleanupRemainsPendingAndBecomesAnAlert(t *testing.T) {
	t.Parallel()

	kit := &machine{runtimeUnavailable: true}
	h := newHub(t, "")
	node := h.online("a sandbox node without its runtime", kit)
	h.sandboxedTopicOn(node.record.ID, "top_runtime", "sandboxed work")

	h.call(http.MethodDelete, "/api/topics/top_runtime", nil, http.StatusNoContent, nil)
	failed, err := h.store.Forget(t.Context(), "top_runtime")
	if err != nil || failed.Results == nil || failed.Results.VMs.Code != "runtime_unavailable" ||
		!slices.Equal(failed.Results.VMs.Leftovers, failed.Manifest.VMs) ||
		failed.Results.Snapshots.Code != "runtime_unavailable" ||
		!slices.Equal(failed.Results.Snapshots.Leftovers, failed.Manifest.Snapshots) {
		t.Fatalf("runtime-unavailable cleanup = %+v, err %v", failed, err)
	}
	if failed.GaveUp || failed.Attempts != 1 {
		t.Fatalf("runtime-unavailable errand = %+v, want one pending attempt", failed)
	}

	h.clock(time.Now().Add(api.ForgetPatience + time.Minute))
	waitFor(t, "runtime-unavailable cleanup to become an alert", func() bool {
		h.overview()
		ending, readErr := h.store.UnfinishedForgets(t.Context())
		if readErr != nil {
			t.Fatalf("read cleanup alerts: %v", readErr)
		}
		return len(ending) == 1 && ending[0].GaveUp
	})
}

func TestCleanupRejectsAnUnrequestedLeftoverWithoutPersistingIt(t *testing.T) {
	t.Parallel()

	kit := &machine{wrongCleanupIdentity: true}
	h := newHub(t, "")
	node := h.online("a node returning the wrong identity", kit)
	h.sandboxedTopicOn(node.record.ID, "top_exact", "sandboxed work")

	h.call(http.MethodDelete, "/api/topics/top_exact", nil, http.StatusNoContent, nil)
	failed, err := h.store.Forget(t.Context(), "top_exact")
	if err != nil {
		t.Fatalf("read failed cleanup: %v", err)
	}
	if failed.Results != nil || slices.Contains(failed.Manifest.VMs, "distributed-topic-other-g1") {
		t.Fatalf("untrusted cleanup acknowledgement was persisted: %+v", failed)
	}
	if failed.Attempts != 1 || failed.GaveUp {
		t.Fatalf("invalid acknowledgement errand = %+v", failed)
	}
}

// A topic on a machine that is away is deleted anyway, and the machine is told
// when it comes back.
//
// The tempting answer is to refuse until the node can confirm its half. It
// leaves the operator with a row they cannot remove — not now, and not
// tomorrow either, because the laptop is in a bag or in a bin — and freezing
// somebody's list around a machine that is gone is a hub problem being handed
// to a person. So the deletion is immediate here and the machine's half is an
// errand.
func TestATopicOnAMachineThatIsAwayIsDeletedAndTheMachineToldLater(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	record := h.enroll("a node that is not here")
	h.topicOn(record.ID, "top_1", "on a machine that is off")

	h.call(http.MethodDelete, "/api/topics/top_1", nil, http.StatusNoContent, nil)

	topics, err := h.store.Topics(t.Context())
	if err != nil {
		t.Fatalf("read the topics: %v", err)
	}
	if len(topics) != 0 {
		t.Fatalf("topics = %+v, want the deleted one gone whatever its machine is doing", topics)
	}

	// The errand is waiting, and nothing has been counted against the node: it
	// was never asked, so it has refused nothing.
	pending, err := h.store.PendingForgets(t.Context(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read the backlog: %v", err)
	}
	if len(pending) != 1 || pending[0].TopicID != "top_1" || pending[0].Attempts != 0 {
		t.Fatalf("backlog = %+v, want one errand nobody has been able to run", pending)
	}

	// The machine comes back, still holding the topic's resources.
	kit := &machine{}
	h.connect(record, kit)

	// A tag with no topic here is not listed.
	if view := h.overview().Topics; len(view) != 0 {
		t.Fatalf("topics = %+v, want the deleted one to stay deleted", view)
	}

	// And the overview is what runs the backlog, so within a poll of anybody
	// looking, the work is ended.
	kit.await(t, "top_1")
	assertCapturedCleanup(t, kit, "top_1")

	waitFor(t, "the errand to be crossed off", func() bool {
		settled, err := h.store.PendingForgets(t.Context(), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatalf("read the backlog: %v", err)
		}

		return len(settled) == 0
	})
}

// A laptop that is never opened again is given up on too.
//
// This is the case the patience is written for, and the first version could not
// reach it: giving up lived inside the failure branch, so it needed a machine
// that was connected and saying no. A machine that is simply never there says
// nothing, so the errand sat in the backlog for ever and the operator was told
// "waiting to tell it" until the end of time.
func TestAMachineThatNeverComesBackIsGivenUpOn(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	gone := h.enroll("a laptop in a bin")
	h.topicOn(gone.ID, "top_1", "work nobody will ever end")

	h.call(http.MethodDelete, "/api/topics/top_1", nil, http.StatusNoContent, nil)

	// While there is still hope, it is "not yet".
	waiting := h.overview().Ending
	if len(waiting) != 1 || waiting[0].GaveUp {
		t.Fatalf("ending = %+v, want the deletion still waiting on that machine", waiting)
	}

	h.clock(time.Now().Add(api.ForgetPatience + time.Minute))

	waitFor(t, "the hub to give up", func() bool {
		ending := h.overview().Ending

		return len(ending) == 1 && ending[0].GaveUp
	})

	// Nothing was ever counted against it: it refused nothing, it was never
	// asked. What ran out is time.
	left, err := h.store.PendingForgets(t.Context(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read the backlog: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("backlog = %+v, want the hub to have stopped asking", left)
	}
}

// A machine that comes back is asked at once, not after the pace.
//
// The pace is for a machine that is refusing. One that was away refused
// nothing, so nothing was written down while it was gone — and the operator
// should not watch a topic they deleted keep running for another half minute
// because of a rule about somebody else's problem.
func TestAMachineThatComesBackIsAskedOnTheNextLook(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	record := h.enroll("a laptop that is shut")
	h.topicOn(record.ID, "top_1", "waiting for me to open it")

	h.call(http.MethodDelete, "/api/topics/top_1", nil, http.StatusNoContent, nil)

	kit := &machine{}
	h.connect(record, kit)

	h.overview()
	kit.await(t, "top_1")
	assertCapturedCleanup(t, kit, "top_1")
}

// A machine that refuses is asked again, and then stopped being asked.
//
// Bounded by time rather than by tries: the backlog is drained whenever anybody
// looks at the hub, so a dozen attempts is half a minute of a machine
// restarting. A week is how long a laptop has to be opened. The topic is
// deleted however the machine behaves — including never.
func TestAMachineThatKeepsRefusingIsEventuallyGivenUpOn(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	kit := &machine{refuse: true}
	node := h.online("a stubborn node", kit)
	h.topicOn(node.record.ID, "top_1", "work that will not end")

	// The operator's half succeeds. Whether the machine cooperates is not
	// something they can do anything about.
	h.call(http.MethodDelete, "/api/topics/top_1", nil, http.StatusNoContent, nil)

	if view := h.overview().Topics; len(view) != 0 {
		t.Fatalf("topics = %+v, want it gone from the list at once", view)
	}
	kit.awaitAsks(t, 1)

	// The operator is told, because the topic's resources are still on that
	// machine and nothing else on the page would say so.
	everything := h.overview()
	if len(everything.Ending) != 1 || everything.Ending[0].Topics != 1 {
		t.Fatalf("ending = %+v, want the deletion that machine has not done", everything.Ending)
	}
	if everything.Ending[0].GaveUp {
		t.Error("gaveUp = true, and the hub has a week's worth of asking left")
	}
	if everything.Ending[0].Trouble == "" {
		t.Error("the operator is not told what the machine said")
	}

	// A week later, having refused all week.
	h.clock(time.Now().Add(api.ForgetPatience + time.Minute))

	asked := kit.asks()
	h.overview()
	kit.awaitAsks(t, asked+1)

	// Waited for on the thing itself, not on the backlog being empty. Once the
	// clock has moved a week, a fresh attempt stamps last_tried_at a week ahead
	// too — so nothing is due, the backlog reads empty whatever the hub decided,
	// and this raced the giving up rather than waiting for it. It passed on a
	// quiet machine and failed in CI, which is the worst way round.
	waitFor(t, "the hub to give up", func() bool {
		// Asked again on every pass, because a drain is single-flight: the one
		// this started may find another still running and do nothing, and then
		// nothing would ever try again.
		h.overview()

		errand, err := h.store.Forget(t.Context(), "top_1")
		if err != nil {
			t.Fatalf("read the errand: %v", err)
		}

		return errand.GaveUp
	})

	// And it says so differently: not "not yet" but "not ever, and it may still
	// be running".
	gaveUp := h.overview().Ending
	if len(gaveUp) != 1 || !gaveUp[0].GaveUp {
		t.Fatalf("ending = %+v, want the one the hub gave up on", gaveUp)
	}
	if gaveUp[0].NodeName != "a stubborn node" {
		t.Errorf("nodeName = %q, want the machine the work is on", gaveUp[0].NodeName)
	}

	// It stays deleted whatever the machine does.
	if view := h.overview().Topics; len(view) != 0 {
		t.Fatalf("topics = %+v, want it still deleted", view)
	}

	// And the operator can put the warning away, which is the only thing left
	// to do about it. A line nobody can take down is a line nobody reads, and
	// there would be one for every machine this ever happened to.
	h.call(http.MethodDelete, "/api/ending/"+node.record.ID, nil, http.StatusNoContent, nil)

	if ending := h.overview().Ending; len(ending) != 0 {
		t.Fatalf("ending = %+v, want it acknowledged", ending)
	}

	// Dismissing the warning is not undoing the deletion.
	if view := h.overview().Topics; len(view) != 0 {
		t.Fatalf("topics = %+v, want the deletion to have outlived the warning", view)
	}
}

// A deletion the hub is still working on is not something to acknowledge.
//
// It has not finished happening. Offering to dismiss it would be offering to
// hide a thing that is still true, and the line goes by itself the moment the
// machine is told.
func TestADeletionStillBeingWorkedOnCannotBeDismissed(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	away := h.enroll("a laptop that is shut")
	h.topicOn(away.ID, "top_1", "still to be ended")

	h.call(http.MethodDelete, "/api/topics/top_1", nil, http.StatusNoContent, nil)
	h.call(http.MethodDelete, "/api/ending/"+away.ID, nil, http.StatusNoContent, nil)

	ending := h.overview().Ending
	if len(ending) != 1 || ending[0].GaveUp {
		t.Fatalf("ending = %+v, want the errand still there and still waiting", ending)
	}
}

// Stopping the hub waits for the drains it started.
//
// The drain outlives the request that spawned it, so without this the daemon
// closes its store while one is still writing to it — and a test closes the
// store it lent this hub. Cancelling would not do: a drain's bookkeeping is
// deliberately uncancellable, because a machine that has just been told to end a
// topic's work must not have that forgotten.
func TestStoppingTheHubWaitsForTheDrainItStarted(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	// A machine that answers when this test says so, and not before. Released on
	// the way out whatever happens: a handler left waiting would hang the
	// server's own shutdown, and a failed assertion would read as a hang.
	holding := make(chan struct{})
	release := sync.OnceFunc(func() { close(holding) })
	defer release()

	kit := &machine{holdForget: holding}

	record := h.enroll("a slow machine")
	h.topicOn(record.ID, "top_1", "work to end")

	// Deleted while it is away, so the errand is left for the drain rather than
	// run inline by the delete.
	h.call(http.MethodDelete, "/api/topics/top_1", nil, http.StatusNoContent, nil)
	h.connect(record, kit)

	h.overview()
	kit.await(t, "top_1")

	stopped := make(chan struct{})
	go func() {
		h.api.Stop()
		close(stopped)
	}()

	// It must not return while the machine is still being asked.
	select {
	case <-stopped:
		t.Fatal("Stop returned while a drain was still in a request")
	case <-time.After(200 * time.Millisecond):
	}

	release()

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop never returned")
	}

	// And nothing new starts afterwards, however hard the page is polled.
	asked := kit.asks()
	h.overview()
	h.overview()
	if now := kit.asks(); now != asked {
		t.Errorf("asked %d times after Stop, want the %d it had", now, asked)
	}
}

// machine is a node that actually forgets what it is told to forget, so a test
// can assert the work is gone rather than that a request was made about it.
type machine struct {
	mu sync.Mutex
	// asked is the tags it has been told to forget, in order.
	asked []string
	// cleanups are the aggregate deletion commands, retained so tests can prove
	// retries carry one durable operation and exact manifest.
	cleanups []protocol.CleanupCommand
	// requests is every method and path this machine was sent.
	requests []string
	// refuse makes it answer every deletion it is told to do with a failure, the way a daemon that cannot write its state file does.
	refuse bool
	// partialCleanup leaves the VM named in an aggregate cleanup command.
	partialCleanup bool
	// runtimeUnavailable cannot inspect either disk-backed sandbox category.
	runtimeUnavailable bool
	// wrongCleanupIdentity reports a leftover the command never authorized.
	wrongCleanupIdentity bool
	// loseCleanup answers one aggregate request without an acknowledgement, as
	// a transport that went away after receiving the command can do.
	loseCleanup bool
	// cleanupFailure injects one aggregate acknowledgement failure by category.
	// cleanupFailures is how many requests fail before the exact acknowledgement.
	cleanupFailure  string
	cleanupFailures int
	// holdForget, if set, keeps a deletion waiting until it is closed — a
	// machine that is slow rather than unwilling.
	holdForget chan struct{}
}

func assertCapturedCleanup(t *testing.T, kit *machine, topic string) {
	t.Helper()
	commands := kit.cleanupCommands()
	if len(commands) != 1 {
		t.Fatalf("cleanup commands=%+v, want one exact captured command", commands)
	}
	command := commands[0]
	identity := protocol.TopicResourceIdentity(topic, 1)
	if command.TopicID != topic || command.OperationID == "" || command.Generation != 1 || command.Resources.Terminals != nil ||
		!slices.Equal(command.Resources.Signing, []string{identity}) || !slices.Equal(command.Resources.VMs, []string{protocol.SandboxResourceIdentity(topic, 1)}) {
		t.Fatalf("cleanup did not capture the topic's sandbox: %+v", command)
	}
}

func (m *machine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Everything, not only the deletions: "the node was never asked" is an
	// assertion several tests make, and a fixture that records one method turns
	// it into a sentence rather than a check.
	m.requests = append(m.requests, r.Method+" "+r.URL.Path)
	if sandboxFileFixture(w, r) {
		return
	}

	if r.Method == http.MethodPost && r.URL.Path == "/topic-cleanup" {
		var command protocol.CleanupCommand
		_ = json.NewDecoder(r.Body).Decode(&command)
		m.cleanups = append(m.cleanups, command)
		m.asked = append(m.asked, command.TopicID)
		if m.holdForget != nil {
			m.mu.Unlock()
			<-m.holdForget
			m.mu.Lock()
		}
		if m.refuse {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		if m.loseCleanup {
			m.loseCleanup = false
			return
		}

		removed := protocol.CleanupResult{Outcome: protocol.CleanupRemoved}
		absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
		result := func(identities []string) protocol.CleanupResult {
			if len(identities) == 0 {
				return absent
			}
			return removed
		}
		ack := protocol.CleanupAck{
			TopicID: command.TopicID, OperationID: command.OperationID, Generation: command.Generation,
			CompletedAt: time.Now().UTC(),
			Terminals:   result(command.Resources.Terminals), VMs: result(command.Resources.VMs),
			Snapshots: result(command.Resources.Snapshots), Prepared: result(command.Resources.Prepared),
			Output: result(command.Resources.Output), Signing: result(command.Resources.Signing),
			Sentinels: result(command.Resources.Sentinels), Minted: result(command.Resources.Minted),
			DockerWorking: result(command.Resources.DockerWorking), DockerVolumes: result(command.Resources.DockerVolumes),
		}
		if m.cleanupFailures > 0 {
			m.cleanupFailures--
			failed := func(identities []string) protocol.CleanupResult {
				return protocol.CleanupResult{
					Outcome: protocol.CleanupFailed, Code: "remove_failed", Message: "injected cleanup failure",
					Leftovers: slices.Clone(identities),
				}
			}
			switch m.cleanupFailure {
			case "vms":
				ack.VMs = failed(command.Resources.VMs)
			case "snapshots":
				ack.Snapshots = failed(command.Resources.Snapshots)
			case "prepared":
				ack.Prepared = failed(command.Resources.Prepared)
			case "output":
				ack.Output = failed(command.Resources.Output)
			case "signing":
				ack.Signing = failed(command.Resources.Signing)
			case "sentinels":
				ack.Sentinels = failed(command.Resources.Sentinels)
			case "minted":
				ack.Minted = failed(command.Resources.Minted)
			case "docker working":
				ack.DockerWorking = failed(command.Resources.DockerWorking)
			case "docker volumes":
				ack.DockerVolumes = failed(command.Resources.DockerVolumes)
			case "unknown inventory":
				ack.VMs = failed([]string{"distributed-topic-other-g1"})
			case "manager unavailable":
				ack.VMs = protocol.CleanupResult{
					Outcome: protocol.CleanupFailed, Code: "runtime_unavailable",
					Message: "the sandbox runtime is unavailable", Leftovers: slices.Clone(command.Resources.VMs),
				}
				ack.Snapshots = protocol.CleanupResult{
					Outcome: protocol.CleanupFailed, Code: "runtime_unavailable",
					Message: "the sandbox runtime is unavailable", Leftovers: slices.Clone(command.Resources.Snapshots),
				}
			case "acknowledgement identity":
				ack.OperationID = "clup_other"
			}
		}
		if m.partialCleanup {
			ack.VMs = protocol.CleanupResult{
				Outcome: protocol.CleanupFailed, Code: "remove_failed", Message: "the VM is still busy",
				Leftovers: slices.Clone(command.Resources.VMs),
			}
		}
		if m.runtimeUnavailable {
			ack.VMs = protocol.CleanupResult{
				Outcome: protocol.CleanupFailed, Code: "runtime_unavailable",
				Message: "the sandbox runtime is unavailable", Leftovers: slices.Clone(command.Resources.VMs),
			}
			ack.Snapshots = protocol.CleanupResult{
				Outcome: protocol.CleanupFailed, Code: "runtime_unavailable",
				Message: "the sandbox runtime is unavailable", Leftovers: slices.Clone(command.Resources.Snapshots),
			}
		}
		if m.wrongCleanupIdentity {
			ack.VMs = protocol.CleanupResult{
				Outcome: protocol.CleanupFailed, Code: "remove_failed", Message: "the wrong VM remains",
				Leftovers: []string{"distributed-topic-other-g1"},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ack)
		return
	}

	// Anything else is a listing — terminals, for the overview — and this
	// machine has none.
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("[]"))
}

// tags is what this machine has been told to forget, in order.
func (m *machine) tags() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.asked)
}

func (m *machine) asks() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.asked)
}

func (m *machine) cleanupCommands() []protocol.CleanupCommand {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.cleanups)
}

// await waits for this machine to be told to forget a tag. The backlog is
// drained after the overview has answered, so there is nothing to synchronise
// on but the errand arriving.
func (m *machine) await(t *testing.T, tag string) {
	t.Helper()

	waitFor(t, "the node to be told to forget "+tag, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()

		return slices.Contains(m.asked, tag)
	})
}

func (m *machine) awaitAsks(t *testing.T, want int) {
	t.Helper()

	waitFor(t, fmt.Sprintf("the node to have been asked %d times", want), func() bool {
		return m.asks() >= want
	})
}

// waitFor polls until something is true or the test gives up on it.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A topic on a machine this hub does not have is refused.
//
// It would be a row nothing can reach: the overview lists topics per node and
// skips the ones whose node it does not know, so it would never be drawn, never
// deleted from a row it does not have, and never taken by forgetting a node
// that does not exist.
func TestATopicOnAMachineThisHubDoesNotHaveIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	h.call(http.MethodPost, "/api/topics",
		map[string]any{"nodeId": "nod_never_enrolled", "name": "nowhere"},
		http.StatusNotFound, nil)

	topics, err := h.store.Topics(t.Context())
	if err != nil {
		t.Fatalf("read the topics: %v", err)
	}
	if len(topics) != 0 {
		t.Fatalf("topics = %+v, want nothing written down", topics)
	}
}

// Every topic runs in a sandbox. A create naming host placement is refused
// before anything is recorded: `sandboxed` is no longer a field of the
// request, so the unknown-field refusal answers it.
func TestCreatingAHostPlacedTopicIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", &machine{})

	var refusal map[string]string
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"requestId": "host-request", "nodeId": node.record.ID, "name": "host work",
		"projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api",
		"sandboxed": false,
	}, http.StatusBadRequest, &refusal)
	if refusal["error"] != `unknown field "sandboxed"` {
		t.Fatalf("refusal = %v, want the unknown placement field named", refusal)
	}
	topics, err := h.store.Topics(t.Context())
	if err != nil {
		t.Fatalf("read the topics: %v", err)
	}
	if len(topics) != 0 {
		t.Fatalf("topics = %+v, want nothing written down", topics)
	}
}

// Hard reset: the operator's rebuild of a topic's VM. The hub forwards one
// command the node answers accepted or refused — completion is the
// preparation's to show.

// resetCatcher records lifecycle commands and answers with the node's accepted
// acknowledgement.
type resetCatcher struct {
	mu            sync.Mutex
	custody       []protocol.LifecycleCommand
	order         []string
	refuseCustody bool // when set, /topic-lifecycle answers 409
	uncertain     bool // when set, the connection ends without an answer
	invalidFile   bool
	sandboxFile   []byte
	hubOnly       bool
}

func (c *resetCatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/sandbox-file") {
		if c.hubOnly {
			_ = json.NewEncoder(w).Encode(protocol.SandboxFile{})
			return
		}
		if c.invalidFile {
			_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: [broken")})
			return
		}
		if c.sandboxFile != nil {
			_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: c.sandboxFile})
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network:\n  allow: [example.com]\n")})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/topic-lifecycle") {
		var command protocol.LifecycleCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		refuseCustody := c.refuseCustody
		if !refuseCustody {
			c.custody = append(c.custody, command)
			c.order = append(c.order, "custody:"+command.OperationID)
		}
		c.mu.Unlock()
		if refuseCustody {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if c.uncertain {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{
			TopicID: command.TopicID, OperationID: command.OperationID,
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("[]"))
}

func (c *resetCatcher) held() []protocol.LifecycleCommand {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.custody)
}

func TestFirstBootRelayDeclarationsComeFromEffectiveConfig(t *testing.T) {
	for _, hubOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "checkout", true: "hub-only"}[hubOnly], func(t *testing.T) {
			h := newRelayHub(t)
			h.useProjectMetadata(t, "acme/payments-api", 71)
			declaration := []byte("relay:\n  leases:\n    - {key: web, subdomain: app, port: 3000, env: [PUBLIC_URL]}\n")
			catcher := &resetCatcher{sandboxFile: declaration, hubOnly: hubOnly}
			if hubOnly {
				if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/payments-api")); err != nil {
					t.Fatal(err)
				}
				if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: string(declaration)}); err != nil {
					t.Fatal(err)
				}
			}
			node := h.online("a machine", catcher)
			created := h.createTopic(map[string]any{
				"requestId": "req_relay_first", "nodeId": node.record.ID, "name": "web",
				"projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api",
			})
			var command protocol.LifecycleCommand
			waitFor(t, "first boot relay command", func() bool {
				for _, sent := range catcher.held() {
					if sent.TopicID == created.Topic.ID {
						command = sent
						return true
					}
				}
				return false
			})
			if command.EffectiveSandboxConfig == nil || command.Relay == nil || command.Relay.Authority != relayHost ||
				len(command.RelayLeases) != 1 || command.RelayLeases[0].Key != "web" || command.RelayLeases[0].Port != 3000 {
				t.Fatalf("first boot command: %+v", command)
			}
			snapshot, found, err := h.store.Lifecycle(t.Context(), created.Topic.ID)
			if err != nil || !found || len(snapshot.RelayDeclarations) != 1 || snapshot.RelayDeclarations[0].Env[0] != "PUBLIC_URL" {
				t.Fatalf("first boot declarations: %+v, found=%v, err=%v", snapshot.RelayDeclarations, found, err)
			}
		})
	}
}

func TestLostBootAcknowledgementRedeliversEntirePinnedCommandAfterInvalidConfig(t *testing.T) {
	h := newRelayHub(t)
	h.useProjectMetadata(t, "acme/payments-api", 71)
	if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/payments-api")); err != nil {
		t.Fatal(err)
	}
	initial, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "relay:\n  leases:\n    - {key: web, subdomain: app, port: 3000}\n"})
	if err != nil {
		t.Fatal(err)
	}
	catcher := &resetCatcher{hubOnly: true, uncertain: true}
	node := h.online("a machine", catcher)
	created := h.createTopic(map[string]any{
		"requestId": "req_lost_boot_ack", "nodeId": node.record.ID, "name": "web",
		"projectId": h.projectID(t, "acme/payments-api"), "dir": "/srv/projects/payments-api",
	})
	var first protocol.LifecycleCommand
	waitFor(t, "first boot delivery", func() bool {
		for _, command := range catcher.held() {
			if command.TopicID == created.Topic.ID {
				first = command
				return true
			}
		}
		return false
	})
	if first.EffectiveSandboxConfig == nil || first.Relay == nil || len(first.RelayLeases) != 1 {
		t.Fatalf("first delivery was not a complete relay boot: %+v", first)
	}
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network: [broken", Generation: initial.Generation}); err != nil {
		t.Fatal(err)
	}
	pending, err := h.store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 || pending[0].OperationID != first.OperationID {
		t.Fatalf("lost acknowledgement queue = %+v, %v", pending, err)
	}
	h.api.KickDrain(t.Context())
	waitFor(t, "redelivery after invalid checkout", func() bool { return len(catcher.held()) >= 2 })
	sent := catcher.held()
	again := sent[len(sent)-1]
	if first.RelayTLS == nil || again.RelayTLS == nil || first.RelayTLS.PrivateKey == again.RelayTLS.PrivateKey || first.RelayTLS.CA != again.RelayTLS.CA {
		t.Fatal("redelivery must refresh the transient leaf under the same guest CA")
	}
	first.RelayTLS, again.RelayTLS = nil, nil
	if !reflect.DeepEqual(again, first) {
		t.Fatalf("redelivery changed pinned command:\nfirst: %+v\nagain: %+v", first, again)
	}
	snap, found, err := h.store.Lifecycle(t.Context(), created.Topic.ID)
	if err != nil || !found || snap.Op.Status != lifecycle.StatusAccepted {
		t.Fatalf("live operation abandoned: %+v, found=%v, err=%v", snap, found, err)
	}
}

// TestHardResetIsForwardedWithTheTopicsDir pins the whole command since the
// default image retired its harness: topic id, mode and the hub's
// own checkout directory, and nothing else.
func TestHardResetIsForwardedWithTheTopicsDir(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2}, http.StatusNoContent, nil)

	sent := catcher.held()
	if len(sent) != 1 {
		t.Fatalf("the node saw %d resets, want 1", len(sent))
	}
	if sent[0].TopicID != "top_vm" || sent[0].Kind != protocol.OperationRecreate ||
		sent[0].Generation != 2 || sent[0].Dir != "/srv/work/top_vm" || sent[0].EffectiveSandboxConfig == nil {
		t.Fatalf("the node was sent %+v", sent[0])
	}
}

func TestResetConfigFailureIsRecordedBeforeCommand(t *testing.T) {
	t.Parallel()
	catcher := &resetCatcher{invalidFile: true}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "broken")
	h.call(http.MethodPost, "/api/topics/top_vm/reset", map[string]any{"mode": "hard", "expectedRevision": 2}, http.StatusConflict, nil)
	if sent := catcher.held(); len(sent) != 0 {
		t.Fatalf("invalid config sent %d lifecycle commands", len(sent))
	}
	snapshot, found, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil || !found || snapshot.Failure == nil || snapshot.Failure.Category != "configuration" || snapshot.Failure.Code != "config_unreadable" {
		t.Fatalf("configuration failure: %+v, found %v, err %v", snapshot, found, err)
	}
}

func TestHardResetRefusesWhatItMust(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	away := h.enroll("an absent machine")
	h.sandboxedTopicOn(away.ID, "top_away", "unreachable work")

	// A mode that is neither reset is refused with the modes named, never
	// quietly treated as either.
	var unknown map[string]string
	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "gentle", "expectedRevision": 2}, http.StatusBadRequest, &unknown)
	if !strings.Contains(unknown["error"], `"soft"`) || !strings.Contains(unknown["error"], `"hard"`) {
		t.Errorf("unknown-mode error = %q, want it naming the two resets", unknown["error"])
	}
	// The refusal matrix is the same for both modes.
	for _, mode := range []string{"hard", "soft"} {
		h.call(http.MethodPost, "/api/topics/top_nope/reset",
			map[string]any{"mode": mode, "expectedRevision": 1}, http.StatusNotFound, nil)
		h.call(http.MethodPost, "/api/topics/top_away/reset",
			map[string]any{"mode": mode, "expectedRevision": 2}, http.StatusConflict, nil)
	}

	// None of those reached a machine.
	if sent := catcher.held(); len(sent) != 0 {
		t.Fatalf("a refused reset reached the node: %+v", sent)
	}
}

// TestSoftResetIsForwarded pins the soft command's whole shape: a snapshot
// boot selects no image, so the command carries the mode and the checkout
// and nothing else.
func TestSoftResetIsForwarded(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "soft", "expectedRevision": 2}, http.StatusNoContent, nil)

	sent := catcher.held()
	if len(sent) != 1 {
		t.Fatalf("the node saw %d resets, want 1", len(sent))
	}
	if sent[0].TopicID != "top_vm" || sent[0].Kind != protocol.OperationRestart ||
		sent[0].Generation != 1 || sent[0].Dir != "/srv/work/top_vm" {
		t.Fatalf("the node was sent %+v", sent[0])
	}
}

// TestResetTurnsTheDurableLifecycle pins what the review of the dialog's
// hub-reading rework demanded: a reset advances the hub's own record, not
// just the node's environment, or every reader of the lifecycle watches the
// old state while the VM rebuilds. Custody of the new operation reaches the
// node before the reset command does, so the rebuild reports against it.
func TestResetTurnsTheDurableLifecycle(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2}, http.StatusNoContent, nil)

	snap, found, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil || !found {
		t.Fatalf("read the lifecycle: found=%v err=%v", found, err)
	}
	if snap.State != lifecycle.StatePreparing {
		t.Fatalf("state = %s, want preparing while the VM rebuilds", snap.State)
	}
	if snap.Generation != 2 {
		t.Fatalf("generation = %d, want 2 — a hard reset fences the old one", snap.Generation)
	}
	if snap.Op == nil || snap.Op.Kind != lifecycle.KindRecreate || snap.Op.ID == "opn_seed_top_vm" {
		t.Fatalf("operation = %+v, want a fresh recreate", snap.Op)
	}

	catcher.mu.Lock()
	order := slices.Clone(catcher.order)
	catcher.mu.Unlock()
	// One command carries both custody and execution; there is no crash window
	// between two requests.
	want := []string{"custody:" + snap.Op.ID}
	if !slices.Equal(order, want) {
		t.Fatalf("the node saw %v, want %v", order, want)
	}

	// A second reset while that operation is still open is refused: the
	// record holds one operation at a time, and the node is already rebuilding.
	var busy struct {
		Error string `json:"error"`
	}
	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": snap.Revision}, http.StatusConflict, &busy)
	if !strings.Contains(busy.Error, snap.Op.ID) {
		t.Errorf("busy error = %q, want it naming the open operation", busy.Error)
	}
}

// TestSoftResetTurnsTheLifecycleWithoutANewGeneration pins the restart half:
// retained disk, same generation, same digest fencing.
func TestSoftResetTurnsTheLifecycleWithoutANewGeneration(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "soft", "expectedRevision": 2}, http.StatusNoContent, nil)

	snap, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil {
		t.Fatalf("read the lifecycle: %v", err)
	}
	if snap.State != lifecycle.StatePreparing || snap.Generation != 1 {
		t.Fatalf("state = %s generation = %d, want preparing at generation 1", snap.State, snap.Generation)
	}
	if snap.Op == nil || snap.Op.Kind != lifecycle.KindRestart {
		t.Fatalf("operation = %+v, want a restart", snap.Op)
	}
}

func TestResetRejectsAStaleRevisionWithTheCurrentSnapshot(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"hard", "soft"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			catcher := &resetCatcher{}
			h := newHub(t, "")
			node := h.online("a machine", catcher)
			h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

			var refused struct {
				protocol.TopicLifecycle
				Error string `json:"error"`
			}
			h.call(http.MethodPost, "/api/topics/top_vm/reset",
				map[string]any{"mode": mode, "expectedRevision": 1},
				http.StatusConflict, &refused)

			if refused.Revision != 2 || refused.State != protocol.LifecycleReady {
				t.Fatalf("current snapshot = %+v, want ready revision 2", refused.TopicLifecycle)
			}
			if refused.Error == "" {
				t.Fatal("stale reset has no operator-readable error")
			}
			if sent := catcher.held(); len(sent) != 0 {
				t.Fatalf("a stale reset reached the node: %+v", sent)
			}
		})
	}
}

// TestARefusedCustodyDeliveryAbandonsTheReset pins the earlier failure exit:
// the node refusing the lifecycle command itself. No reset command is sent at
// all, the operation is abandoned, and the record is not left preparing.
func TestARefusedCustodyDeliveryAbandonsTheReset(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{refuseCustody: true}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	var refused map[string]string
	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2}, http.StatusBadGateway, &refused)
	if !strings.Contains(refused["error"], "did not take the reset") {
		t.Fatalf("error = %q", refused["error"])
	}
	if sent := catcher.held(); len(sent) != 0 {
		t.Fatalf("a reset command was sent despite refused custody: %+v", sent)
	}

	snap, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil {
		t.Fatalf("read the lifecycle: %v", err)
	}
	if snap.State != lifecycle.StateFailed || snap.Op == nil ||
		snap.Op.Status != lifecycle.StatusFailed || snap.Op.Failure == nil ||
		snap.Op.Failure.Code != "lifecycle_not_started" {
		t.Fatalf("after refused custody: state=%s op=%+v", snap.State, snap.Op)
	}

	// And the way out is open.
	catcher.mu.Lock()
	catcher.refuseCustody = false
	catcher.mu.Unlock()
	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 4}, http.StatusNoContent, nil)
}

func TestAnUncertainResetDeliveryKeepsItsDurableIntent(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{uncertain: true}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	var accepted protocol.TopicLifecycle
	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2}, http.StatusAccepted, &accepted)
	if accepted.State != protocol.LifecyclePreparing || accepted.Operation == nil ||
		accepted.Operation.Status != protocol.OperationAccepted {
		t.Fatalf("accepted lifecycle = %+v", accepted)
	}

	pending, err := h.store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 || pending[0].OperationID != accepted.Operation.ID {
		t.Fatalf("pending delivery = %+v, err %v", pending, err)
	}
}

// A startup drain redelivers a recreate the previous Hub committed before it
// could reach the node. The same active operation then accepts the node's late,
// daemon-and-generation-fenced success report.
func TestStartupRedispatchesAnAcceptedResetAndItsLateReportSettlesIt(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	current, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil {
		t.Fatalf("read the lifecycle: %v", err)
	}
	// The previous Hub process died after this commit and before delivery.
	if _, err := h.store.IntendLifecycle(
		t.Context(), "top_vm", lifecycle.KindRecreate, "opn_orphan", current.Revision,
	); err != nil {
		t.Fatalf("intend: %v", err)
	}

	h.api.KickDrain(t.Context())
	waitFor(t, "the startup drain to redispatch the recreate", func() bool {
		for _, command := range catcher.held() {
			if command.OperationID == "opn_orphan" && command.Kind == protocol.OperationRecreate &&
				command.Generation == 2 {
				return true
			}
		}
		return false
	})

	daemon := "ins_" + node.record.ID
	removed := protocol.CleanupResult{Outcome: protocol.CleanupRemoved}
	absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	if _, err := h.store.ApplyLifecycleProgress(t.Context(), "top_vm", lifecycle.Progress{
		OperationID: "opn_orphan", Generation: 2, Daemon: daemon,
		Seq: 1, Status: lifecycle.StatusSucceeded, Digest: "sha256:late",
		Cleanup: &protocol.CleanupAck{
			TopicID: "top_vm", OperationID: "opn_orphan", Generation: 2, CompletedAt: time.Now().UTC(),
			Terminals: absent, VMs: removed, Snapshots: removed, Prepared: removed, Output: removed,
			Signing: removed, Sentinels: removed, Minted: removed, DockerWorking: absent, DockerVolumes: absent,
		},
	}, daemon); err != nil {
		t.Fatalf("apply the late completion: %v", err)
	}

	snap, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil {
		t.Fatalf("read the lifecycle: %v", err)
	}
	if snap.State != lifecycle.StateReady || snap.Op == nil ||
		snap.Op.Status != lifecycle.StatusSucceeded || snap.Digest != "sha256:late" {
		t.Fatalf("late completion did not settle the recreate: state=%s op=%+v", snap.State, snap.Op)
	}
}

// The durable drain treats reset operations like prepare operations: every
// accepted command is deliverable after the process that committed it dies.
func TestTheDrainDeliversResetOperations(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	current, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil {
		t.Fatalf("read the lifecycle: %v", err)
	}
	if _, err := h.store.IntendLifecycle(
		t.Context(), "top_vm", lifecycle.KindRecreate, "opn_mid_handler", current.Revision,
	); err != nil {
		t.Fatalf("intend: %v", err)
	}

	// A pending PREPARE queued after the reset: the queue is ordered by
	// creation, so this operation's arrival at the node proves the pass
	// already walked past the reset — the synchronization point that makes
	// the nothing-happened assertion below meaningful.
	if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{
		ID: "top_after", NodeID: node.record.ID, Name: "queued after", ProjectID: h.projectID(t, "acme/payments-api"), Repo: "acme/payments-api",
		Dir: "/srv/work/top_after", NameSource: store.NameUser,
	}, "opn_after_prepare", store.ExecutionProfile{}); err != nil {
		t.Fatalf("create the trailing topic: %v", err)
	}

	h.api.KickDrain(t.Context())

	deadline := time.Now().Add(10 * time.Second)
	for {
		catcher.mu.Lock()
		custody := slices.Clone(catcher.custody)
		catcher.mu.Unlock()
		var sawPrepare, sawReset bool
		for _, command := range custody {
			if command.OperationID == "opn_mid_handler" {
				sawReset = true
			}
			if command.OperationID == "opn_after_prepare" {
				sawPrepare = true
			}
		}
		if sawPrepare && sawReset {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the drain never delivered the trailing prepare: %+v", custody)
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _, err := h.store.Lifecycle(t.Context(), "top_vm")
	if err != nil {
		t.Fatalf("read the lifecycle: %v", err)
	}
	if snap.Op == nil || snap.Op.Status != lifecycle.StatusAccepted {
		t.Fatalf("the delivered reset changed without a progress report: %+v", snap.Op)
	}
}

// Config drift: the hub compares the provenance the node reported at build
// time — stored on the topic row, the durable home — with the checkout's
// current state, asked of the node on demand over its tunnel. The comparison
// only ever feeds a badge; nothing here reloads or rebuilds anything.

// configStateCatcher is a node that answers the config-state route with a
// configured current state and records what it was asked.
type configStateCatcher struct {
	mu     sync.Mutex
	asked  []string
	answer protocol.SandboxFile
	status int // 0 answers 200
}

func (c *configStateCatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/sandbox-file") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
		return
	}
	c.mu.Lock()
	c.asked = append(c.asked, r.URL.RequestURI())
	answer, status := c.answer, c.status
	c.mu.Unlock()
	if status != 0 {
		http.Error(w, "no state", status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (c *configStateCatcher) sawAsks() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.asked)
}

// A topic without provenance needs a preparation to establish its baseline.
func TestConfigDriftIsUnrecordedForATopicBuiltBeforeProvenance(t *testing.T) {
	t.Parallel()

	catcher := &configStateCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	var drift map[string]bool
	h.call(http.MethodGet, "/api/topics/top_vm/config-drift", nil, http.StatusOK, &drift)
	if drift["recorded"] || !drift["changed"] {
		t.Fatalf("drift = %v, want unrecorded and needing preparation", drift)
	}
	if asks := catcher.sawAsks(); len(asks) != 0 {
		t.Fatalf("the node was asked %v about a topic with no record", asks)
	}
}

// The comparison itself: the node's current state against the stored build,
// asked at the checkout the hub's own row names — the same word the reset
// command travels with — so the answer survives a node restart.
func TestConfigDriftComparesTheStoredBuildWithTheNodesCurrentState(t *testing.T) {
	t.Parallel()

	built := protocol.SandboxFile{Present: true, Bytes: []byte("network:\n  allow: [api.example.com]\n"), HeadCommit: "commit_built"}
	catcher := &configStateCatcher{answer: built}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	composed, err := sandbox.Compose(built.Bytes, nil, catalog)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(composed)
	if err != nil {
		t.Fatal(err)
	}
	runtimeHash, err := sandbox.RuntimeConfigHash(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := h.store.SetTopicProvenance(
		t.Context(), "top_vm", runtimeHash, built.HeadCommit,
	); err != nil || !ok {
		t.Fatalf("store the built provenance: %v (recorded %v)", err, ok)
	}

	var drift map[string]bool
	h.call(http.MethodGet, "/api/topics/top_vm/config-drift", nil, http.StatusOK, &drift)
	if !drift["recorded"] || drift["changed"] {
		t.Fatalf("drift = %v, want recorded and unchanged while nothing moved", drift)
	}
	asks := catcher.sawAsks()
	if len(asks) != 1 || !strings.Contains(asks[0], "/topics/top_vm/sandbox-file") ||
		!strings.Contains(asks[0], "dir="+url.QueryEscape("/srv/work/top_vm")) {
		t.Fatalf("the node was asked %v, want the config-state route with the topic's dir", asks)
	}

	for name, current := range map[string]protocol.SandboxFile{
		"changed config": {Present: true, Bytes: []byte("network:\n  allow: [other.example.com]\n")},
		"invalid YAML":   {Present: true, Bytes: []byte("build: [broken")},
	} {
		catcher.mu.Lock()
		catcher.answer = current
		catcher.mu.Unlock()
		var drifted api.TopicConfigDriftResponse
		h.call(http.MethodGet, "/api/topics/top_vm/config-drift", nil, http.StatusOK, &drifted)
		if !drifted.Recorded || !drifted.Changed {
			t.Errorf("%s: drift = %v, want recorded and changed", name, drifted)
		}
	}
}

func TestHubEditChangesRuntimeDriftWithoutCheckoutEdit(t *testing.T) {
	t.Parallel()
	catcher := &configStateCatcher{answer: protocol.SandboxFile{Present: false, HeadCommit: "head"}}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "hub-only")
	initial, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  allow: [first.example.com]\n"})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	composed, err := sandbox.Compose(nil, []byte(initial.YAML), catalog)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(composed)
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
	var drift api.TopicConfigDriftResponse
	h.call(http.MethodGet, "/api/topics/top_vm/config-drift", nil, http.StatusOK, &drift)
	if drift.Changed || !drift.Recorded {
		t.Fatalf("unchanged hub-only config: %+v", drift)
	}
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  allow: [second.example.com]\n", Generation: initial.Generation}); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, "/api/topics/top_vm/config-drift", nil, http.StatusOK, &drift)
	if !drift.Changed || drift.ConfigError != "" {
		t.Fatalf("hub edit drift: %+v", drift)
	}
}

// The refusal matrix, the reset route's shape: the hub owns placement and
// answers for what it can, and a node that cannot answer is named rather than
// guessed around.
func TestConfigDriftRefusesWhatItMust(t *testing.T) {
	t.Parallel()

	catcher := &configStateCatcher{status: http.StatusNotFound}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	away := h.enroll("an absent machine")
	h.sandboxedTopicOn(away.ID, "top_away", "unreachable work")
	for _, topic := range []string{"top_vm", "top_away"} {
		if ok, err := h.store.SetTopicProvenance(t.Context(), topic, "v1:built", "commit"); err != nil || !ok {
			t.Fatalf("store provenance for %s: %v (recorded %v)", topic, err, ok)
		}
	}

	h.call(http.MethodGet, "/api/topics/top_nope/config-drift", nil, http.StatusNotFound, nil)
	h.call(http.MethodGet, "/api/topics/top_away/config-drift", nil, http.StatusConflict, nil)
	// A node that cannot answer about the checkout is a gateway problem, not a
	// clean "unchanged": the app shows no badge rather than a guessed one.
	var drift api.TopicConfigDriftResponse
	h.call(http.MethodGet, "/api/topics/top_vm/config-drift", nil, http.StatusOK, &drift)
	if !drift.Changed || drift.ConfigError == "" {
		t.Fatalf("failed composition: %+v", drift)
	}
}

// The operator reads a topic's stored denials off the hub alone — the durable
// record answers with count and recency whether or not the node is around.
func TestTopicDenialsAnswerTheOperator(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a machine", &machine{})
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	seen := time.Date(2026, time.August, 18, 9, 0, 0, 0, time.UTC)
	if err := h.store.RecordTopicDenials(t.Context(), "top_vm", []protocol.DeniedHost{
		{Peer: "example.com", Port: "443", Count: 7, LastSeen: seen},
	}, &protocol.DenialSaturation{Count: 37, LastSeen: seen.Add(time.Minute)}); err != nil {
		t.Fatalf("store denials: %v", err)
	}

	var answer api.TopicDenialsResponse
	h.call(http.MethodGet, "/api/topics/top_vm/denials", nil, http.StatusOK, &answer)
	if len(answer.Denials) != 1 {
		t.Fatalf("denials = %+v, want one", answer.Denials)
	}
	got := answer.Denials[0]
	if got.Peer != "example.com" || got.Port != "443" || got.Count != 7 ||
		!got.LastSeen.Equal(seen) || !got.FirstSeen.Equal(seen) {
		t.Fatalf("denial = %+v, want the stored aggregate", got)
	}
	if answer.Saturation == nil || answer.Saturation.Count != 37 ||
		!answer.Saturation.LastSeen.Equal(seen.Add(time.Minute)) {
		t.Fatalf("saturation = %+v, want the stored runtime warning", answer.Saturation)
	}

	// A topic with none answers an empty list, never null; a topic that does
	// not exist answers 404.
	h.sandboxedTopicOn(node.record.ID, "top_quiet", "quiet work")
	var quiet api.TopicDenialsResponse
	h.call(http.MethodGet, "/api/topics/top_quiet/denials", nil, http.StatusOK, &quiet)
	if quiet.Denials == nil || len(quiet.Denials) != 0 {
		t.Fatalf("quiet topic = %+v, want an empty list", quiet.Denials)
	}
	h.call(http.MethodGet, "/api/topics/top_nope/denials", nil, http.StatusNotFound, nil)
}

type networkPolicyNode struct {
	allow  []string
	status int
}

func (n networkPolicyNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/sandbox-file") {
		http.NotFound(w, r)
		return
	}
	if n.status != 0 {
		http.Error(w, "policy unavailable", n.status)
		return
	}
	if r.URL.Query().Get("dir") == "" || requestedProject(r).Validate() != nil {
		http.Error(w, "missing checkout", http.StatusBadRequest)
		return
	}
	file, err := yaml.Marshal(map[string]any{"network": map[string]any{"allow": n.allow}})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: file})
}

func TestTopicDenialsClassifyAgainstCurrentAndAppliedPolicy(t *testing.T) {
	t.Parallel()

	appliedAt := time.Date(2026, time.August, 22, 9, 0, 0, 0, time.UTC)
	nodePolicy := networkPolicyNode{
		allow: []string{
			"PENDING.EXAMPLE.COM",
			"not-api.suffix.example.com",
			"ports.example.com",
		},
	}
	h := newHub(t, "")
	node := h.online("a machine", nodePolicy).record.ID
	h.sandboxedTopicOn(node, "top_vm", "sandboxed work")
	config, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network: {}\n"})
	if err != nil {
		t.Fatal(err)
	}
	denials := []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "api.example.com", Port: "443", Count: 1, LastSeen: appliedAt},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "again.example.com", Port: "443", Count: 1, LastSeen: appliedAt.Add(time.Millisecond)},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "pending.example.com", Port: "443", Count: 1, LastSeen: appliedAt},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "new.example.com", Port: "8443", Count: 1, LastSeen: appliedAt},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "api.suffix.example.com", Port: "443", Count: 1, LastSeen: appliedAt},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "one.wild.example.com", Port: "443", Count: 1, LastSeen: appliedAt},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "ports.example.com", Port: "8443", Count: 1, LastSeen: appliedAt},
	}
	if err := h.store.RecordTopicDenials(t.Context(), "top_vm", denials, nil); err != nil {
		t.Fatalf("store denials: %v", err)
	}
	if err := h.store.RecordTopicNetworkApplied(t.Context(), "top_vm", protocol.TopicNetworkApplied{
		EnvironmentGeneration: 1, FleetAllow: []string{},
		TopicID: "top_vm", Generation: config.Generation - 1, AppliedAt: appliedAt,
		Allow: []string{"API.EXAMPLE.COM:443", "again.example.com"},
	}); err != nil {
		t.Fatalf("store applied policy: %v", err)
	}

	var answer api.TopicDenialsResponse
	h.call(http.MethodGet, "/api/topics/top_vm/denials", nil, http.StatusOK, &answer)
	if !answer.PolicyAvailable || answer.CurrentGeneration != config.Generation || answer.AppliedGeneration != config.Generation-1 ||
		!answer.ChangesPending {
		t.Fatalf("policy metadata = %+v, want available generations 12/11 with changes pending", answer)
	}
	byPeer := make(map[string]api.TopicDenialView, len(answer.Denials))
	for _, denial := range answer.Denials {
		byPeer[denial.Peer] = denial
	}
	for peer, state := range map[string]string{
		"api.example.com":        "rule-active",
		"again.example.com":      "denied-again",
		"pending.example.com":    "pending-restart",
		"new.example.com":        "denied",
		"api.suffix.example.com": "denied",
		"one.wild.example.com":   "denied",
		"ports.example.com":      "denied",
	} {
		if got := byPeer[peer].State; got != state {
			t.Errorf("%s state = %q, want %q", peer, got, state)
		}
	}
	if got := byPeer["new.example.com"]; got.Allow != "new.example.com:8443" || got.Reason != "" {
		t.Errorf("actionable denial = %+v, want its exact allow rule and no refusal reason", got)
	}
	for _, peer := range []string{"api.suffix.example.com", "one.wild.example.com", "ports.example.com"} {
		if got := byPeer[peer]; got.Allow == "" {
			t.Errorf("%s was not left actionable after its false-positive match was rejected: %+v", peer, got)
		}
	}
}

func TestRepoFileAllowMakesDenialPanelPendingAtGenerationZero(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("repo-only sandbox", networkPolicyNode{allow: []string{"pending.example.com"}})
	h.sandboxedTopicOn(node.record.ID, "top_vm", "repo-only")
	seen := time.Date(2026, time.September, 25, 9, 0, 0, 0, time.UTC)
	if err := h.store.RecordTopicNetworkApplied(t.Context(), "top_vm", protocol.TopicNetworkApplied{TopicID: "top_vm", EnvironmentGeneration: 1, FleetAllow: []string{}, Generation: 0, AppliedAt: seen, Allow: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTopicDenials(t.Context(), "top_vm", []protocol.DeniedHost{{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "pending.example.com", Port: "443", Count: 1, LastSeen: seen}}, nil); err != nil {
		t.Fatal(err)
	}
	var panel api.TopicDenialsResponse
	h.call(http.MethodGet, "/api/topics/top_vm/denials", nil, http.StatusOK, &panel)
	if !panel.PolicyAvailable || panel.CurrentGeneration != 0 || panel.AppliedGeneration != 0 || !panel.ChangesPending || len(panel.Denials) != 1 || panel.Denials[0].State != "pending-restart" {
		t.Fatalf("repo-only pending policy: %+v", panel)
	}
}

// A known domain is labelled with its groups and offered the catalogue's rule —
// a wildcard entry's leading-dot suffix — and a suffix rule in either policy
// view covers every name under it, exactly as the node's firewall reads it.
func TestTopicDenialsNameKnownDomainsAndMatchSuffixRules(t *testing.T) {
	t.Parallel()

	appliedAt := time.Date(2026, time.September, 18, 9, 0, 0, 0, time.UTC)
	h := newHub(t, "")
	node := h.online("a machine", networkPolicyNode{
		allow: []string{".pending.example.com", ".other.example.com:8443"},
	}).record.ID
	h.sandboxedTopicOn(node, "top_vm", "sandboxed work")
	config, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network: {}\n"})
	if err != nil {
		t.Fatal(err)
	}
	denial := func(peer, port string) protocol.DeniedHost {
		return protocol.DeniedHost{
			Direction: "egress", Protocol: "tcp", PeerKind: "domain",
			Peer: peer, Port: port, Count: 1, LastSeen: appliedAt,
		}
	}
	if err := h.store.RecordTopicDenials(t.Context(), "top_vm", []protocol.DeniedHost{
		denial("proxy.golang.org", "443"),
		denial("raw.githubusercontent.com", "443"),
		denial("api.active.example.com", "443"),
		denial("one.pending.example.com", "443"),
		denial("pending.example.com", "443"),
		denial("notpending.example.com", "443"),
		denial("one.other.example.com", "443"),
	}, nil); err != nil {
		t.Fatalf("store denials: %v", err)
	}
	if err := h.store.RecordTopicNetworkApplied(t.Context(), "top_vm", protocol.TopicNetworkApplied{
		EnvironmentGeneration: 1, FleetAllow: []string{},
		TopicID: "top_vm", Generation: config.Generation - 1, AppliedAt: appliedAt,
		Allow: []string{".active.example.com"},
	}); err != nil {
		t.Fatalf("store applied policy: %v", err)
	}

	var answer api.TopicDenialsResponse
	h.call(http.MethodGet, "/api/topics/top_vm/denials", nil, http.StatusOK, &answer)
	byPeer := make(map[string]api.TopicDenialView, len(answer.Denials))
	for _, denial := range answer.Denials {
		byPeer[denial.Peer] = denial
	}
	for peer, state := range map[string]string{
		"api.active.example.com":  "rule-active",
		"one.pending.example.com": "pending-restart",
		"pending.example.com":     "pending-restart",
		"notpending.example.com":  "denied",
		// The suffix rule names another port.
		"one.other.example.com": "denied",
	} {
		if got := byPeer[peer].State; got != state {
			t.Errorf("%s state = %q, want %q", peer, got, state)
		}
	}
	if got := byPeer["proxy.golang.org"]; got.Allow != ".golang.org:443" ||
		!slices.Contains(got.Known, "Go") {
		t.Errorf("proxy.golang.org = %+v, want the Go label and Go's suffix rule", got)
	}
	if got := byPeer["raw.githubusercontent.com"]; got.Allow != ".githubusercontent.com:443" ||
		!slices.Contains(got.Known, "GitHub") {
		t.Errorf("raw.githubusercontent.com = %+v, want the GitHub label and the suffix rule", got)
	}
	if got := byPeer["notpending.example.com"]; len(got.Known) != 0 || got.Allow != "notpending.example.com:443" {
		t.Errorf("an unknown host = %+v, want no label and its exact rule", got)
	}
}

func TestTopicDenialsAreUnavailableWithoutBothPolicyViews(t *testing.T) {
	t.Parallel()

	appliedAt := time.Date(2026, time.August, 22, 9, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name       string
		connect    bool
		node       networkPolicyNode
		hasApplied bool
	}{
		{name: "node away", hasApplied: true},
		{name: "current policy request fails", connect: true, node: networkPolicyNode{status: http.StatusInternalServerError}, hasApplied: true},
		{name: "no applied snapshot", connect: true, node: networkPolicyNode{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHub(t, "")
			var nodeID string
			if test.connect {
				nodeID = h.online("a machine", test.node).record.ID
			} else {
				nodeID = h.enroll("an away machine").ID
			}
			h.sandboxedTopicOn(nodeID, "top_vm", "sandboxed work")
			if err := h.store.RecordTopicDenials(t.Context(), "top_vm", []protocol.DeniedHost{{
				Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "api.example.com",
				Port: "443", Count: 1, LastSeen: appliedAt,
			}}, nil); err != nil {
				t.Fatalf("store denial: %v", err)
			}
			if test.hasApplied {
				if err := h.store.RecordTopicNetworkApplied(t.Context(), "top_vm", protocol.TopicNetworkApplied{
					EnvironmentGeneration: 1, FleetAllow: []string{},
					TopicID: "top_vm", Generation: 8, AppliedAt: appliedAt,
					Allow: []string{"api.example.com"},
				}); err != nil {
					t.Fatalf("store applied policy: %v", err)
				}
			}

			var answer api.TopicDenialsResponse
			h.call(http.MethodGet, "/api/topics/top_vm/denials", nil, http.StatusOK, &answer)
			if answer.PolicyAvailable || len(answer.Denials) != 1 || answer.Denials[0].State != "unavailable" ||
				answer.Denials[0].Reason == "" || answer.Denials[0].Allow != "" {
				t.Fatalf("answer = %+v, want an unavailable denial with its reason and no action", answer)
			}
		})
	}
}

// A project-backed topic is accepted rather than created: the durable topic,
// its lifecycle at revision 1 and the initial prepare land in one answer, the
// status location points at the lifecycle route, and the operation waits on
// the delivery queue for its node.
func TestAProjectTopicIsAcceptedWithItsDurableLifecycle(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	// An offline node leaves preparation queued while the real drain runs.
	node := h.enroll("an offline node")

	response := h.raw(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.ID, "name": "sandboxed work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d, want 202", response.StatusCode)
	}
	var accepted protocol.TopicCreateAccepted
	if err := json.NewDecoder(response.Body).Decode(&accepted); err != nil {
		t.Fatalf("decode: %v", err)
	}

	want := "/api/topics/" + accepted.Topic.ID + "/lifecycle"
	if location := response.Header.Get("Location"); location != want {
		t.Fatalf("Location = %q, want %q", location, want)
	}
	made := accepted.Lifecycle
	if made.State != protocol.LifecyclePreparing || made.Generation != 1 || made.Revision != 1 {
		t.Fatalf("lifecycle = %+v", made)
	}
	if made.Operation == nil || made.Operation.Kind != protocol.OperationPrepare ||
		made.Operation.Status != protocol.OperationAccepted {
		t.Fatalf("operation = %+v", made.Operation)
	}

	var read protocol.TopicLifecycle
	h.scanned("before reading accepted lifecycle")
	h.call(http.MethodGet, want, nil, http.StatusOK, &read)
	if read.TopicID != accepted.Topic.ID || read.Revision != 1 || read.Operation == nil ||
		read.Operation.ID != made.Operation.ID {
		t.Fatalf("status location = %+v, failure = %+v", read, read.Failure)
	}

	pending, err := h.store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 || pending[0].TopicID != accepted.Topic.ID ||
		pending[0].OperationID != made.Operation.ID {
		t.Fatalf("delivery queue = %+v, err %v", pending, err)
	}
}

// commandCatcher is a node that records every lifecycle command it is sent
// and answers the way a real node does: 202 naming the same operation. When
// told to refuse, it answers 500 — a node whose acceptance store cannot
// write, say — and when told to misname, it acknowledges a different
// operation, which must count for nothing.
type commandCatcher struct {
	mu       sync.Mutex
	commands []protocol.LifecycleCommand
	refuse   bool
	misname  bool
	abort    bool
	called   chan struct{}
	// hold makes it sit on its next request until the hub gives up waiting —
	// a node that is reachable and wedged, which is what a delivery timeout
	// is. It clears itself, so the node recovers for the retry.
	hold bool
}

func (c *commandCatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if sandboxFileFixture(w, r) {
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/topic-lifecycle" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))

		return
	}

	c.mu.Lock()
	var command protocol.LifecycleCommand
	_ = json.NewDecoder(r.Body).Decode(&command)
	c.commands = append(c.commands, command)
	hold := c.hold
	c.hold = false
	abort := c.abort
	c.abort = false
	called := c.called
	c.mu.Unlock()
	if called != nil {
		called <- struct{}{}
	}

	if hold {
		<-r.Context().Done()

		return
	}
	if abort {
		panic(http.ErrAbortHandler)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refuse {
		http.Error(w, "the acceptance store is unwritable", http.StatusInternalServerError)

		return
	}
	acknowledged := command.OperationID
	if c.misname {
		acknowledged = "opn_someone_else"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{
		TopicID: command.TopicID, OperationID: acknowledged,
	})
}

func (c *commandCatcher) caught() []protocol.LifecycleCommand {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.commands)
}

// awaitLifecycleCommand establishes that the node received the operation before
// a fixture reports its outcome. Read the store, not the overview: polling the
// overview would itself kick delivery and hide a missing create-time drain.
func (h *hub) awaitLifecycleCommand(topicID, operationID string, caught func() []protocol.LifecycleCommand) {
	h.t.Helper()
	waitFor(h.t, "the node to receive operation "+operationID, func() bool {
		state, found, err := h.store.Lifecycle(h.t.Context(), topicID)
		if err != nil || !found || state.Op == nil || state.Op.ID != operationID {
			h.t.Fatalf("operation %s precondition: found=%v state=%+v error=%v", operationID, found, state.Record, err)
		}
		if state.Op.Status == lifecycle.StatusFailed {
			h.t.Fatalf("operation %s failed before delivery: %+v", operationID, state.Op.Failure)
		}
		for _, command := range caught() {
			if command.TopicID == topicID && command.OperationID == operationID {
				return true
			}
		}
		return false
	})
}

// The create's own commit kicks delivery: the node holds the command within a
// moment of the 202, carrying the hub-assigned identities, the placement and
// the hashed profile, and the queue is empty once the node has answered.
func TestAnAcceptedOperationIsDeliveredToItsNode(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	h.api.Relay = &relay.Leases{Config: relay.Config{Host: "relay.example.com:31000", Scheme: "https"}}
	catcher := &commandCatcher{}
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "sandboxed work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)

	waitFor(t, "the command to reach the node", func() bool {
		return len(catcher.caught()) == 1
	})
	command := catcher.caught()[0]
	if command.TopicID != accepted.Topic.ID || command.OperationID != accepted.Lifecycle.Operation.ID ||
		command.Kind != protocol.OperationPrepare || command.Generation != 1 ||
		command.Repo != "acme/payments-api" || command.Dir != "/srv/projects/payments-api" {
		t.Fatalf("command = %+v", command)
	}
	if command.ProfileHash == "" {
		t.Fatal("the command carries no profile hash")
	}
	if command.Relay == nil || command.Relay.Authority != "relay.example.com:31000" || command.Relay.Scheme != "https" {
		t.Fatalf("boot authority = %+v", command.Relay)
	}

	waitFor(t, "the queue to empty", func() bool {
		pending, err := h.store.PendingLifecycleDeliveries(t.Context())
		if err != nil {
			t.Fatalf("read the queue: %v", err)
		}

		return len(pending) == 0
	})
}

// A node that is away or acknowledges the wrong operation leaves
// the intent pending — nothing durable changes, and the next look asks again.
func TestAnUnansweredDeliveryStaysPending(t *testing.T) {
	t.Parallel()

	catcher := &commandCatcher{misname: true}
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)

	waitFor(t, "the delivery to be tried", func() bool {
		return len(catcher.caught()) >= 1
	})
	pending, err := h.store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v err %v", pending, err)
	}

	// The overview is what runs the queue, so looking tries again.
	// Kicked per poll rather than once: a kick landing mid-pass is
	// honoured by a rerun, but this test should not depend on it.
	waitFor(t, "the delivery to be retried", func() bool {
		h.overview()

		return len(catcher.caught()) >= 2
	})
}

func TestADrainAbandonsAnOperationAfterALaterExplicitRefusal(t *testing.T) {
	t.Parallel()

	catcher := &commandCatcher{abort: true, called: make(chan struct{}, 3)}
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	select {
	case <-catcher.called:
	case <-time.After(2 * time.Second):
		t.Fatal("the uncertain first delivery never reached the node")
	}

	catcher.mu.Lock()
	catcher.refuse = true
	catcher.mu.Unlock()
	h.overview()
	select {
	case <-catcher.called:
	case <-time.After(2 * time.Second):
		t.Fatal("the refusal delivery never reached the node")
	}

	waitFor(t, "the explicit refusal to settle the operation", func() bool {
		snap, found, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
		if err != nil {
			t.Fatalf("read lifecycle: %v", err)
		}
		return found && snap.State == lifecycle.StateFailed && snap.Op != nil &&
			snap.Op.Status == lifecycle.StatusFailed && snap.Op.Failure != nil &&
			snap.Op.Failure.Code == "lifecycle_not_started"
	})
	pending, err := h.store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending deliveries = %+v, err %v", pending, err)
	}

	h.overview()
	select {
	case <-catcher.called:
		t.Fatal("the terminal operation was delivered again")
	case <-time.After(100 * time.Millisecond):
	}
	if commands := catcher.caught(); len(commands) != 2 {
		t.Fatalf("commands = %+v, want one uncertain attempt and one refusal", commands)
	}
}

// A wedged node is a timeout, not an answer: the attempt changes nothing
// durable, and once the node recovers, the next look delivers the same
// operation once more and the queue empties.
func TestADeliveryTimeoutLeavesDurableIntent(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	catcher := &commandCatcher{hold: true}
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)

	waitFor(t, "the wedged delivery to be tried", func() bool {
		return len(catcher.caught()) >= 1
	})
	pending, err := h.store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v err %v", pending, err)
	}

	// Longer than waitFor's usual patience on purpose: the first attempt dies
	// only when the hub's own five-second node timeout runs out.
	deadline := time.Now().Add(15 * time.Second)
	for {
		h.overview()
		settled, err := h.store.PendingLifecycleDeliveries(t.Context())
		if err != nil {
			t.Fatalf("read the queue: %v", err)
		}
		if len(settled) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the recovered node was never asked again: %+v", catcher.caught())
		}
		time.Sleep(50 * time.Millisecond)
	}

	commands := catcher.caught()
	if len(commands) != 2 || commands[1].OperationID != accepted.Lifecycle.Operation.ID {
		t.Fatalf("commands = %+v, want the same operation asked exactly twice", commands)
	}
}

// A topic whose node was away at create is delivered when somebody looks
// after the node is back — the drain is reconnect-adjacent by construction.
func TestDeliveryWaitsForTheNodeAndCatchesUp(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	absent := h.enroll("an absent node")

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": absent.ID, "name": "queued work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)

	h.overview()
	pending, err := h.store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v err %v", pending, err)
	}

	catcher := &commandCatcher{}
	h.connect(absent, catcher)
	waitFor(t, "the command to reach the reconnected node", func() bool {
		h.overview()

		return len(catcher.caught()) == 1
	})
	waitFor(t, "the queue to empty", func() bool {
		pending, err := h.store.PendingLifecycleDeliveries(t.Context())
		if err != nil {
			t.Fatalf("read the queue: %v", err)
		}

		return len(pending) == 0
	})
}

// SBX-07.13, the two-client sequence rather than a fabricated stale number.
//
// Both clients read the same snapshot. One acts on it and its mutation lands;
// the other, still holding the revision it read, acts a moment later. The
// second gets 409 carrying the snapshot the first produced — including the
// operation the first one started, so the loser can see what happened — and no
// second operation exists, on the hub or on the node.
func TestTwoClientsActingOnOneRevisionLeaveExactlyOneOperation(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_two_clients", "sandboxed work")

	// What both clients are looking at.
	var read protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/top_two_clients/lifecycle", nil, http.StatusOK, &read)
	if read.Operation == nil || read.Operation.Status != protocol.OperationSucceeded {
		t.Fatalf("the topic both clients read = %+v, want a settled one", read)
	}
	shared := read.Revision

	// The first client restarts.
	h.call(http.MethodPost, "/api/topics/top_two_clients/reset",
		map[string]any{"mode": "soft", "expectedRevision": shared}, http.StatusNoContent, nil)

	var current protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/top_two_clients/lifecycle", nil, http.StatusOK, &current)
	if current.Revision != shared+1 || current.Operation == nil ||
		current.Operation.Kind != protocol.OperationRestart {
		t.Fatalf("after the first client = %+v", current)
	}

	// The second client, on the revision it read, asks to recreate.
	var refused struct {
		protocol.TopicLifecycle
		Error string `json:"error"`
	}
	h.call(http.MethodPost, "/api/topics/top_two_clients/reset",
		map[string]any{"mode": "hard", "expectedRevision": shared},
		http.StatusConflict, &refused)

	// The 409 is the snapshot the first client produced, not the one the second
	// was holding: the loser is told what happened rather than what it assumed.
	if refused.Revision != current.Revision || refused.Operation == nil ||
		refused.Operation.ID != current.Operation.ID ||
		refused.Operation.Kind != protocol.OperationRestart {
		t.Fatalf("the refusal snapshot = %+v, want the first client's operation", refused.TopicLifecycle)
	}
	if refused.Error == "" {
		t.Fatal("the refusal has no operator-readable reason")
	}

	// And exactly one operation exists: the first client's. Nothing about the
	// second reached the node, and the record still holds only the restart.
	waitFor(t, "the first client's restart to reach the node", func() bool {
		return len(catcher.held()) == 1
	})
	if sent := catcher.held(); sent[0].Kind != protocol.OperationRestart ||
		sent[0].OperationID != current.Operation.ID {
		t.Fatalf("the node was asked for %+v, want only the first client's restart", sent)
	}
	var after protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/top_two_clients/lifecycle", nil, http.StatusOK, &after)
	if after.Revision != current.Revision || after.Operation.ID != current.Operation.ID {
		t.Fatalf("the refusal moved the record: %+v", after)
	}
}

// Every sandboxed topic is born pinned to an exact image version: the current
// one — the version `latest` resolves to — unless the operator named an older
// published one. The pin is on the row, the create answer and the lifecycle
// every client reads.
func TestASandboxedTopicIsCreatedPinnedToAnImageVersion(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", &machine{})

	var current protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "current work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &current)
	if current.Lifecycle.ImageTag != fixtureCurrentImage {
		t.Errorf("image tag = %q, want the current version", current.Lifecycle.ImageTag)
	}

	var older protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "older work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api", "imageTag": "3.0.0",
	}, http.StatusAccepted, &older)
	if older.Lifecycle.ImageTag != "3.0.0" {
		t.Errorf("image tag = %q, want the version asked for", older.Lifecycle.ImageTag)
	}

	var read protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+older.Topic.ID+"/lifecycle", nil, http.StatusOK, &read)
	if read.ImageTag != "3.0.0" {
		t.Errorf("lifecycle image tag = %q, want the stored pin", read.ImageTag)
	}
}

// A version the registry does not publish is refused before a topic exists.
func TestTopicCreationRefusesAnImageVersionItCannotHonour(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useSandboxImages(t, nil)
	node := h.online("a node", &machine{})

	var unpublished map[string]string
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "impossible", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api", "imageTag": "9.9.9",
	}, http.StatusBadRequest, &unpublished)
	if !strings.Contains(unpublished["error"], "9.9.9") {
		t.Errorf("error = %q, want the version named", unpublished["error"])
	}

	// A version below the contract floor is published, and still not offered.
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "too old", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api", "imageTag": "2.9.0",
	}, http.StatusBadRequest, nil)

	if topics, err := h.store.Topics(t.Context()); err != nil || len(topics) != 0 {
		t.Fatalf("a refused create left %d topics (err %v)", len(topics), err)
	}
}

// A topic starts no harness, so a create naming a harness is refused as an
// unknown field rather than read with the harness silently dropped.
func TestTopicCreationRefusesAHarnessField(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("a node", &machine{})
	const requestID = "req_with_harness"
	var refusal map[string]string
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "requestId": requestID,
		"imageTag": "3.0.0", "harness": "claude-code",
	}, http.StatusBadRequest, &refusal)
	if refusal["error"] != `unknown field "harness"` {
		t.Fatalf("harness refusal = %v", refusal)
	}
	if _, found, err := h.store.TopicByCreateRequest(t.Context(), requestID); err != nil || found {
		t.Fatalf("refused create recorded a topic = %v, %v", found, err)
	}
}

// When the registry refuses to list the repository there is no list, so there
// is no version to pin a sandboxed topic to — and none is invented.
func TestASandboxedTopicIsRefusedWhenTheRegistryCannotBeAsked(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", &machine{})
	if err := h.store.ClearRegistryCredential(t.Context(), sandboxImageHost); err != nil {
		t.Fatalf("clear the credential: %v", err)
	}

	var refused map[string]string
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "sandboxed work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusConflict, &refused)
	if !strings.Contains(refused["error"], "ghcr.io refused to list the published versions") {
		t.Errorf("error = %q, want the refused listing named", refused["error"])
	}
}

// Destroy & recreate is where the version moves: a hard reset may name another
// published one, which is on the row and on the command before it is sent. A
// hard reset that names none keeps the pin, and a restart cannot name one at
// all — it boots the disk it kept.
func TestHardResetMovesTheImagePinAndSoftResetCannot(t *testing.T) {
	t.Parallel()

	catcher := &resetCatcher{}
	h := newHub(t, "")
	h.useSandboxImages(t, nil)
	node := h.online("a machine", catcher)
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")

	var refused map[string]string
	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "soft", "expectedRevision": 2, "imageTag": "3.0.0"},
		http.StatusBadRequest, &refused)
	if !strings.Contains(refused["error"], "Destroy & recreate") {
		t.Errorf("error = %q, want the restart's refusal", refused["error"])
	}

	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2, "imageTag": "9.9.9"},
		http.StatusBadRequest, nil)

	h.call(http.MethodPost, "/api/topics/top_vm/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2, "imageTag": "3.0.1"},
		http.StatusNoContent, nil)
	sent := catcher.held()
	if len(sent) != 1 {
		t.Fatalf("the node saw %d resets, want 1", len(sent))
	}
	if sent[0].ImageTag != "3.0.1" {
		t.Errorf("command image tag = %q, want the version the reset named", sent[0].ImageTag)
	}
	topic, _, err := h.store.FindTopic(t.Context(), "top_vm")
	if err != nil {
		t.Fatalf("read the topic: %v", err)
	}
	if topic.ImageTag != "3.0.1" {
		t.Errorf("stored pin = %q, want the version the reset named", topic.ImageTag)
	}

	// And a recreate that names nothing rebuilds the environment at the
	// version the topic is already held to.
	h.sandboxedTopicOn(node.record.ID, "top_kept", "other work")
	h.call(http.MethodPost, "/api/topics/top_kept/reset",
		map[string]any{"mode": "hard", "expectedRevision": 2}, http.StatusNoContent, nil)
	sent = catcher.held()
	if last := sent[len(sent)-1]; last.ImageTag != fixtureCurrentImage {
		t.Errorf("command image tag = %q, want the pin kept", last.ImageTag)
	}
}

// A topic is refused for a node that reports it cannot run sandboxes, with the
// node and its reason named: every topic runs in one, and the New topic dialog
// refuses the same node from the same /health answer.
func TestATopicOnANodeThatCannotRunSandboxesIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	healthOf := func(capability protocol.SandboxCapability) http.Handler {
		catcher := &commandCatcher{}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(protocol.Health{Sandbox: capability})
				return
			}
			catcher.ServeHTTP(w, r)
		})
	}
	incapable := h.online("plain machine", healthOf(protocol.SandboxCapability{
		Reason: "hardware virtualisation is not available",
	}))
	capable := h.online("sandbox machine", healthOf(protocol.SandboxCapability{Supported: true, Healthy: true}))

	var refusal map[string]string
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": incapable.record.ID, "requestId": "req_incapable", "imageTag": fixtureCurrentImage,
	}, http.StatusConflict, &refusal)
	if want := "could not create a topic on node plain machine because it cannot run sandboxes: hardware virtualisation is not available"; refusal["error"] != want {
		t.Fatalf("refusal = %q, want %q", refusal["error"], want)
	}
	if _, found, err := h.store.TopicByCreateRequest(t.Context(), "req_incapable"); err != nil || found {
		t.Fatalf("a refused create recorded a topic: %v, %v", found, err)
	}

	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": capable.record.ID, "requestId": "req_capable", "imageTag": fixtureCurrentImage,
	}, http.StatusAccepted, nil)
}
