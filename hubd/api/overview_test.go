package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// topicOn records one on the hub, which is where topics live.
// topicOn records a topic the way creating one through the API would: named,
// and carrying where the name came from. A name given here is the operator's,
// which is what a topic they typed a name into looks like in the database. Pass
// none to get one the hub derived, which is what may still be improved upon.
func (h *hub) topicOn(node, id, name string, started ...time.Time) {
	h.t.Helper()

	source := store.NameUser
	if name == "" {
		name, source = id, store.NameDefault
	}

	h.namedTopicOn(node, id, name, source, started...)
}

func (h *hub) namedTopicOn(node, id, name, source string, started ...time.Time) {
	h.t.Helper()

	when := at(0)
	if len(started) > 0 {
		when = started[0]
	}

	if _, err := createTestTopic(h.t.Context(), h.store, store.Topic{
		ID: id, NodeID: node, Name: name, Dir: "/srv/work/" + id,
		NameSource: source, CreatedAt: store.Stamp(when),
	}); err != nil {
		h.t.Fatalf("create topic %s: %v", id, err)
	}
}

func at(minutes int) time.Time {
	return time.Date(2026, time.July, 29, 12, 0, 0, 0, time.UTC).Add(
		time.Duration(minutes) * time.Minute,
	)
}

func (h *hub) overview() api.Overview {
	h.t.Helper()

	var everything api.Overview
	h.call(http.MethodGet, "/api/overview", nil, http.StatusOK, &everything)

	return everything
}

// The list is stable: newest topic first.
func TestTopicsAreOrderedNewestFirst(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing()).record.ID
	h.topicOn(node, "top_blocked", "blocked", at(0))
	h.topicOn(node, "top_working", "working", at(1))
	h.topicOn(node, "top_idle", "idle", at(2))

	order := []string{}
	for _, view := range h.overview().Topics {
		order = append(order, view.Topic.ID)
	}

	want := []string{"top_idle", "top_working", "top_blocked"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestAStoppedTopicGoesAfterActiveAndAnArchivedOneLast(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	id := h.online("a node", nothing()).record.ID
	h.topicOn(id, "top_stopped", "stopped", at(0))
	h.topicOn(id, "top_plain", "plain", at(1))
	h.topicOn(id, "top_archived", "archived", at(2))
	h.call(http.MethodPut, "/api/topic-views/"+id+"/top_stopped",
		map[string]any{"stopped": true}, http.StatusOK, nil)
	h.call(http.MethodPut, "/api/topic-views/"+id+"/top_archived",
		map[string]any{"archived": true}, http.StatusOK, nil)

	views := h.overview().Topics
	order := []string{}
	for _, view := range views {
		order = append(order, view.Topic.ID)
	}

	// The stopped one goes behind every active topic; the archived one is the
	// newest and still last.
	want := []string{"top_plain", "top_stopped", "top_archived"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", order, want)
	}

	// Stopped reaches the wire: the sidebar splits its lanes on it.
	if !views[1].Stopped || views[0].Stopped {
		t.Fatalf("stopped flags: %v/%v", views[0].Stopped, views[1].Stopped)
	}
}

func TestAnEmptyFleetIsListsRatherThanNulls(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	response := h.raw(http.MethodGet, "/api/overview", nil)
	defer func() { _ = response.Body.Close() }()

	var raw map[string]json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&raw); err != nil {
		t.Fatalf("decode: %v", err)
	}

	for _, field := range []string{"topics", "unreachable"} {
		if string(raw[field]) != "[]" {
			t.Fatalf("%s = %s, want []", field, raw[field])
		}
	}
}

// A topic carries where its work starts.
func TestATopicSaysWhereItStarts(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", nothing())
	h.topicOn(node.record.ID, "top_1", "somewhere in particular")

	view := h.overview().Topics
	if len(view) != 1 || view[0].Topic.Dir != "/srv/work/top_1" {
		t.Fatalf("dir = %+v, want where the topic starts", view)
	}
}

// And a topic carries the day it started, which the rail draws.
func TestATopicSaysWhenItStarted(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.topicOn(h.online("a node", nothing()).record.ID, "top_1", "started a while ago", at(7))

	view := h.overview().Topics
	if len(view) != 1 || !view[0].Topic.CreatedAt.Equal(at(7)) {
		t.Fatalf("createdAt = %v, want %v", view[0].Topic.CreatedAt, at(7))
	}
}

// A topic with nothing running in it is still a topic — which is only
// expressible now that the hub keeps them. The node forgot it existed the
// moment its last process ended.
func TestATopicWithNothingRunningIsStillListed(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.topicOn(h.online("a node", nothing()).record.ID, "top_1", "nothing started yet")

	view := h.overview().Topics
	if len(view) != 1 || view[0].Topic.Name != "nothing started yet" {
		t.Fatalf("topics = %+v, want the empty one", view)
	}
	if view[0].Terminals == nil || len(view[0].Terminals) != 0 {
		t.Errorf("terminals = %+v, want an empty list rather than null", view[0].Terminals)
	}
}

func TestTheOverviewNamesTheFailedTerminalListOperation(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("unreachable node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/terminals" {
			t.Errorf("node request = %s %s, want GET /terminals", r.Method, r.URL.Path)
		}
		// Close the real loopback connection without a response.
		panic(http.ErrAbortHandler)
	}))

	overview := h.overview()
	if len(overview.Unreachable) != 1 {
		t.Fatalf("unreachable = %+v, want one node", overview.Unreachable)
	}
	transportErr := &url.Error{Op: "Get", URL: node.server.URL + "/terminals", Err: io.EOF}
	want := "Could not list terminals: " + transportErr.Error()
	if got := overview.Unreachable[0]; got.ID != node.record.ID || got.Reason != want {
		t.Fatalf("unreachable = %+v, want node %s with reason %q", got, node.record.ID, want)
	}
}

// A node that answers its terminal list with an error is unreachable for the
// poll: an empty terminal list would close the operator's open terminal tab
// while its shell still runs.
func TestAFailedTerminalListMarksTheNodeUnreachable(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node without its terminal list", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/terminals" {
			http.Error(w, "terminal table unavailable", http.StatusInternalServerError)
			return
		}
		nothing().ServeHTTP(w, r)
	}))
	h.topicOn(node.record.ID, "top_1", "work with an open terminal")

	overview := h.overview()
	if len(overview.Unreachable) != 1 || overview.Unreachable[0].ID != node.record.ID ||
		!strings.HasPrefix(overview.Unreachable[0].Reason, "Could not list terminals: ") {
		t.Fatalf("unreachable = %+v, want node %s with the failed terminal list", overview.Unreachable, node.record.ID)
	}
	if len(overview.Topics) != 1 || !overview.Topics[0].NodeAway {
		t.Fatalf("topics = %+v, want the topic marked away", overview.Topics)
	}
}

// A disconnected node's topic remains visible and marked; its terminals are
// withheld, because whether those processes are still there is the one thing
// only the machine can say (SBX-16.6).
func TestATopicOnAnUnreachableNodeIsMarkedRatherThanHidden(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	sulking := h.enroll("the sulking one")
	h.topicOn(sulking.ID, "top_1", "work on a machine that is not answering")

	everything := h.overview()

	if len(everything.Topics) != 1 {
		t.Fatalf("topics = %+v, want the one on the machine that is away", everything.Topics)
	}
	if !everything.Topics[0].NodeAway {
		t.Error("nodeAway = false, and the row would claim the topic is simply empty")
	}
	if everything.Topics[0].NodeName != "the sulking one" {
		t.Errorf("nodeName = %q, want the machine it is on", everything.Topics[0].NodeName)
	}
	if everything.Topics[0].Terminals == nil || len(everything.Topics[0].Terminals) != 0 {
		t.Fatalf("terminals = %+v, want an empty list while the node is away",
			everything.Topics[0].Terminals)
	}
}

// And a machine that is not connected at all is the same case.
//
// This is the one the deletion backlog exists for: a laptop that is shut. Its
// work is the operator's to see, put away and delete, all of which the hub can
// do without it.
func TestTopicsOnAMachineThatIsNotConnectedAreStillTheOperators(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	away := h.enroll("a laptop that is shut")
	h.topicOn(away.ID, "top_1", "waiting for me to open it")

	view := h.overview().Topics
	if len(view) != 1 || !view[0].NodeAway {
		t.Fatalf("topics = %+v, want the work on the machine that is off", view)
	}
	if len(view[0].Terminals) != 0 {
		t.Errorf("terminals = %+v, want none while the node is away", view[0].Terminals)
	}
	// Including where it starts.
	if view[0].Topic.Dir != "/srv/work/top_1" {
		t.Errorf("dir = %q, want where the topic starts", view[0].Topic.Dir)
	}

	// And it can be deleted from there, which is the point: the row is where
	// delete lives.
	h.call(http.MethodDelete, "/api/topics/top_1", nil, http.StatusNoContent, nil)

	if left := h.overview().Topics; len(left) != 0 {
		t.Fatalf("topics = %+v, want it deleted", left)
	}
}

// The fleet row's share of a topic's durable lifecycle, so the front page can
// say where every environment sits without asking a machine about any of them.
//
// Absence stays absence: a topic with no record carries none, because migration
// absence is no record and not a state (SBX-07.16).
func TestTheOverviewCarriesEachTopicsLifecycleSummary(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	node := h.online("a node", &machine{})

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "sandboxed", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)

	views := map[string]api.TopicView{}
	for _, view := range h.overview().Topics {
		views[view.Topic.ID] = view
	}

	summary := views[accepted.Topic.ID].Lifecycle
	if summary == nil {
		t.Fatalf("the project topic carries no lifecycle summary: %+v", views[accepted.Topic.ID])
	}
	if summary.State != protocol.LifecyclePreparing || summary.Generation != 1 ||
		summary.Revision != accepted.Lifecycle.Revision {
		t.Errorf("summary = %+v, want preparing at generation 1 and the accepted revision", summary)
	}
	if summary.Operation == nil || summary.Operation.ID != accepted.Lifecycle.Operation.ID ||
		summary.Operation.Kind != protocol.OperationPrepare ||
		summary.Operation.Status != protocol.OperationAccepted {
		t.Errorf("operation summary = %+v, want the accepted prepare", summary.Operation)
	}
}
