package api_test

import (
	"bufio"
	"net/http"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// The stats relay is the output relay's twin: a pipe with authentication on
// both ends and no memory in the middle. What it adds is the one thing only
// the hub knows — the topic's directory — which it states to the node on the
// way past.
func TestTheHubRelaysTopicStatsAsTheyArrive(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")

	release := make(chan struct{})
	asked := make(chan string, 1)
	sawAuth := make(chan string, 1)
	node := h.online("worker", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/topics/tpc_live/stats" {
			http.NotFound(w, r)

			return
		}
		asked <- r.URL.RawQuery
		sawAuth <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("event: stats\ndata: {\"at\":\"2026-09-06T12:00:00Z\"}\n\n"))
		flusher.Flush()
		// Held open: the second reading exists only after the first crossed,
		// which is what proves the relay does not buffer.
		<-release
		_, _ = w.Write([]byte("event: stats\ndata: {\"at\":\"2026-09-06T12:00:02Z\"}\n\n"))
		flusher.Flush()
	}))
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "tpc_live", NodeID: node.record.ID, Name: "watched", Dir: "/srv/work dir",
		NameSource: store.NameUser, CreatedAt: store.Stamp(at(0)),
	}); err != nil {
		t.Fatalf("create the topic: %v", err)
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		h.url+"/api/topics/tpc_live/stats", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	request.Header.Set("Origin", appOrigin)
	request.Header.Set("Authorization", "Bearer "+h.token)
	answer, err := h.client.Do(request)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK ||
		!strings.HasPrefix(answer.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, content-type %q", answer.StatusCode, answer.Header.Get("Content-Type"))
	}

	// The node was asked with the hub-held node credential and the hub's own
	// directory — the operator's token must not cross, and the node must not
	// have to guess where the topic's directory is.
	if got := <-asked; got != "dir=%2Fsrv%2Fwork+dir" {
		t.Fatalf("the node was asked with %q, want the topic's directory", got)
	}
	if got := <-sawAuth; got != "Bearer "+node.token {
		t.Fatalf("the node saw credential %q, want its own", got)
	}

	reader := bufio.NewReader(answer.Body)
	first := readFrame(t, reader)
	if !strings.Contains(first, "event: stats") || !strings.Contains(first, "12:00:00Z") {
		t.Fatalf("first frame = %q", first)
	}

	close(release)
	second := readFrame(t, reader)
	if !strings.Contains(second, "12:00:02Z") {
		t.Fatalf("second frame = %q", second)
	}
}

// The node serves the guest's numbers or refuses, and its refusal reaches the
// operator as it is.
func TestTheStatsRelayPassesTheNodesRefusalThrough(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")

	asked := make(chan string, 1)
	node := h.online("worker", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/topics/tpc_vm/stats" {
			http.NotFound(w, r)
			return
		}
		asked <- r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		// Gone, as the node sends it: a VM whose layer predates the verb is
		// the permanent refusal, and a fixture that answered 409 would be
		// relaying a status the node never gives.
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(`{"error":"this sandbox predates live stats; restart the topic"}`))
	}))
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "tpc_vm", NodeID: node.record.ID, Name: "in a VM", Dir: "/srv/work/tpc_vm", NameSource: store.NameUser, CreatedAt: store.Stamp(at(0)),
	}); err != nil {
		t.Fatalf("create the sandboxed topic: %v", err)
	}

	var refused map[string]string
	h.call(http.MethodGet, "/api/topics/tpc_vm/stats", nil, http.StatusGone, &refused)
	if got := <-asked; got != "dir=%2Fsrv%2Fwork%2Ftpc_vm" {
		t.Fatalf("the node was asked with %q, want the topic's directory", got)
	}
	// The node's refusal is the operator's answer, word for word: the hub has
	// nothing to add about a VM it cannot see.
	if !strings.Contains(refused["error"], "restart the topic") {
		t.Fatalf("the node's refusal was rewritten: %v", refused)
	}
}

// What cannot stream answers as itself: an unknown topic is the hub's 404, and
// an away node is the design's answer — the dashboard's durable half stays
// readable, and what the machine is doing right now is not to be had.
func TestTheStatsRelayAnswersWhatItCannotStream(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")

	var refused map[string]string
	h.call(http.MethodGet, "/api/topics/tpc_missing/stats", nil, http.StatusNotFound, &refused)

	away := h.enroll("sleeper")
	h.topicOn(away.ID, "tpc_away", "on the away machine")
	h.call(http.MethodGet, "/api/topics/tpc_away/stats", nil, http.StatusBadGateway, &refused)
	if !strings.Contains(refused["error"], "live stats are unavailable") {
		t.Fatalf("the away answer does not say what is unavailable: %v", refused)
	}
}
