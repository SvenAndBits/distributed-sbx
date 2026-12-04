package api_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// The relay is a pipe with authentication on both ends and no memory in the
// middle: events cross as the node frames them, each one the moment it
// exists, with the client's Last-Event-ID carried to the node and the node's
// credential added by the hub alone.
func TestTheHubRelaysOperationOutputAsItArrives(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")

	release := make(chan struct{})
	sawLastID := make(chan string, 1)
	sawAuth := make(chan string, 1)
	node := h.online("worker", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/topics/tpc_out/operations/opn_1/output" {
			http.NotFound(w, r)

			return
		}
		sawLastID <- r.Header.Get("Last-Event-ID")
		sawAuth <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("id: 8\nevent: line\ndata: {\"operationId\":\"opn_1\",\"seq\":8,\"kind\":\"line\",\"line\":\"Cloning into 'widgets'...\"}\n\n"))
		flusher.Flush()
		// Held open: the second event exists only after the first crossed,
		// which is what proves the relay does not buffer to the end.
		<-release
		_, _ = w.Write([]byte("event: end\ndata: {\"operationId\":\"opn_1\",\"kind\":\"end\"}\n\n"))
		flusher.Flush()
	}))
	h.topicOn(node.record.ID, "tpc_out", "with output")

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		h.url+"/api/topics/tpc_out/operations/opn_1/output", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	request.Header.Set("Origin", appOrigin)
	request.Header.Set("Authorization", "Bearer "+h.token)
	request.Header.Set("Last-Event-ID", "7")
	answer, err := h.client.Do(request)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK ||
		!strings.HasPrefix(answer.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, content-type %q", answer.StatusCode, answer.Header.Get("Content-Type"))
	}

	// The node was asked with the hub-held node credential and the client's
	// resume position — the operator's own token must not cross.
	if got := <-sawLastID; got != "7" {
		t.Fatalf("the node saw Last-Event-ID %q, want the client's 7", got)
	}
	if got := <-sawAuth; got != "Bearer "+node.token {
		t.Fatalf("the node saw credential %q, want its own", got)
	}

	// The first event arrives while the node still holds the stream open:
	// nothing about the relay waits for the end.
	reader := bufio.NewReader(answer.Body)
	first := readFrame(t, reader)
	if !strings.Contains(first, "id: 8") || !strings.Contains(first, "Cloning into") {
		t.Fatalf("first frame = %q", first)
	}

	close(release)
	second := readFrame(t, reader)
	if !strings.Contains(second, "event: end") {
		t.Fatalf("second frame = %q", second)
	}
}

// A real output store starts empty, retains the prior operation on retry,
// then opens the new file. Neither startup window is a permanently lost log.
func TestOperationOutputWaitsForTheCurrentLog(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	output := &oplog.Store{Dir: filepath.Join(t.TempDir(), "output")}
	node := h.online("worker", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		output.Serve(w, r, parts[2], parts[4])
	}))
	initial, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{
		ID: "tpc_out", NodeID: node.record.ID, Name: "output", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets",
	}, "opn_1", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/topics/tpc_out/operations/"
	h.call(http.MethodGet, path+"opn_1/output", nil, http.StatusAccepted, nil)
	h.call(http.MethodGet, path+"unknown/output", nil, http.StatusNotFound, nil)
	writer, err := output.Start("tpc_out", "opn_1")
	if err != nil {
		t.Fatal(err)
	}
	writer.Write([]byte("first attempt\n"))
	if err := writer.Finish(); err != nil {
		t.Fatal(err)
	}
	failed, err := h.store.ApplyLifecycleProgress(t.Context(), initial.TopicID, lifecycle.Progress{
		OperationID: "opn_1", Generation: initial.Generation, Daemon: "ins_output", Seq: 1,
		Status:  lifecycle.StatusFailed,
		Failure: &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Message: "setup failed"},
	}, "ins_output")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := h.store.IntendLifecycle(t.Context(), initial.TopicID, lifecycle.KindRecreate, "opn_2", failed.Revision)
	if err != nil {
		t.Fatal(err)
	}
	// The old file exists, so the node answers 410 for the new ID. The hub
	// knows which operation is new, including before the first running report.
	h.call(http.MethodGet, path+"opn_2/output", nil, http.StatusAccepted, nil)
	if _, err := h.store.ApplyLifecycleProgress(t.Context(), initial.TopicID, lifecycle.Progress{
		OperationID: "opn_2", Generation: retry.Generation, Daemon: "ins_output", Seq: 1,
		Status: lifecycle.StatusRunning, Phase: "creating the VM",
	}, "ins_output"); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, path+"opn_2/output", nil, http.StatusAccepted, nil)
	writer, err = output.Start("tpc_out", "opn_2")
	if err != nil {
		t.Fatal(err)
	}
	writer.Write([]byte("fresh output\n"))
	if err := writer.Finish(); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, path+"opn_2/output", nil, http.StatusOK, nil)
	h.call(http.MethodGet, path+"opn_1/output", nil, http.StatusGone, nil)
	if _, err := h.store.ApplyLifecycleProgress(t.Context(), initial.TopicID, lifecycle.Progress{
		OperationID: "opn_2", Generation: retry.Generation, Daemon: "ins_output", Seq: 2,
		Status:  lifecycle.StatusFailed,
		Failure: &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Message: "setup failed again"},
	}, "ins_output"); err != nil {
		t.Fatal(err)
	}
	if err := output.Remove("tpc_out"); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, path+"opn_2/output", nil, http.StatusNotFound, nil)
}

func TestOutputAbsenceObservedBeforeFailureStaysPending(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	output := &oplog.Store{Dir: filepath.Join(t.TempDir(), "output")}
	missing := make(chan struct{}, 1)
	proceed := make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(release)
	node := h.online("worker", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := output.Read("tpc_fast", "opn_fast")
		if errors.Is(err, oplog.ErrNoOutput) {
			missing <- struct{}{}
			select {
			case <-proceed:
				http.Error(w, err.Error(), http.StatusNotFound)
			case <-r.Context().Done():
			}
			return
		}
		output.Serve(w, r, "tpc_fast", "opn_fast")
	}))
	initial, err := h.store.CreateTopicLifecycle(ctx, store.Topic{
		ID: "tpc_fast", NodeID: node.record.ID, Name: "fast failure", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets",
	}, "opn_fast", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		h.url+"/api/topics/tpc_fast/operations/opn_fast/output", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", appOrigin)
	request.Header.Set("Authorization", "Bearer "+h.token)
	type response struct {
		answer *http.Response
		err    error
	}
	result := make(chan response, 1)
	go func() {
		answer, err := h.client.Do(request)
		result <- response{answer, err}
	}()
	select {
	case <-missing:
	case <-ctx.Done():
		t.Fatal("the output request never observed the missing file")
	}
	writer, err := output.Start(initial.TopicID, initial.Op.ID)
	if err != nil {
		t.Fatal(err)
	}
	writer.Write([]byte("fast failure diagnostic\n"))
	if err := writer.Finish(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.ApplyLifecycleProgress(ctx, initial.TopicID, lifecycle.Progress{
		OperationID: initial.Op.ID, Generation: initial.Generation, Daemon: "ins_output", Seq: 1,
		Status:  lifecycle.StatusFailed,
		Failure: &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Message: "fast failure diagnostic"},
	}, "ins_output"); err != nil {
		t.Fatal(err)
	}
	// The terminal report overtakes the missing-file response, but the log
	// now exists. This response must not permanently stop the client's watch.
	release()
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatal(got.err)
		}
		_ = got.answer.Body.Close()
		if got.answer.StatusCode != http.StatusAccepted {
			t.Fatalf("stale absence = %d, want pending", got.answer.StatusCode)
		}
	case <-ctx.Done():
		t.Fatal("the held output response did not finish")
	}
	answer, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	if answer.StatusCode != http.StatusOK || !strings.Contains(string(body), "fast failure diagnostic") {
		t.Fatalf("subsequent output = %d %q, want the retained failure", answer.StatusCode, body)
	}
}

// readFrame reads one SSE frame — up to its blank line — or fails loudly.
func readFrame(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var frame strings.Builder
	for time.Now().Before(deadline) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("the stream ended mid-frame: %v (read %q)", err, frame.String())
		}
		if line == "\n" {
			if frame.Len() > 0 {
				return frame.String()
			}

			continue
		}
		frame.WriteString(line)
	}
	t.Fatalf("no frame within the deadline; read %q", frame.String())

	return ""
}

// What cannot stream answers as itself: the node's own refusal crosses with
// its status and body, an unknown topic is the hub's 404, and an away node is
// the design's answer — lifecycle stays readable, output is unavailable.
func TestTheOutputRelayAnswersWhatItCannotStream(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")

	node := h.online("worker", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(`{"error":"that operation's output was replaced by a later operation's"}`))
	}))
	h.topicOn(node.record.ID, "tpc_out", "with output")

	var refused map[string]string
	h.call(http.MethodGet, "/api/topics/tpc_out/operations/opn_old/output", nil,
		http.StatusGone, &refused)
	if !strings.Contains(refused["error"], "replaced by a later operation") {
		t.Fatalf("the node's refusal was rewritten: %v", refused)
	}

	h.call(http.MethodGet, "/api/topics/tpc_missing/operations/opn_1/output", nil,
		http.StatusNotFound, &refused)

	away := h.enroll("sleeper")
	h.topicOn(away.ID, "tpc_away", "on the away machine")
	h.call(http.MethodGet, "/api/topics/tpc_away/operations/opn_1/output", nil,
		http.StatusBadGateway, &refused)
	if !strings.Contains(refused["error"], "output is unavailable") {
		t.Fatalf("the away answer does not say what is unavailable: %v", refused)
	}
}

// An operationId is one path segment however it is spelled: the mux decodes
// an encoded slash, so an id carrying `..%2F` would otherwise walk the node
// credential onto an arbitrary node GET. The relay escapes it back, and the
// node answers for the literal — nonexistent — operation instead.
func TestAnEncodedSlashCannotWalkOutOfTheOutputRoute(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")

	asked := make(chan string, 1)
	node := h.online("worker", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.EscapedPath()
		http.NotFound(w, r)
	}))
	h.topicOn(node.record.ID, "tpc_out", "with output")

	// The node's plain 404 crosses as it is — no JSON to decode.
	h.call(http.MethodGet,
		"/api/topics/tpc_out/operations/..%2F..%2F..%2Fterminals%3Fx=/output", nil,
		http.StatusNotFound, nil)
	path := <-asked
	if !strings.HasPrefix(path, "/topics/tpc_out/operations/") || !strings.HasSuffix(path, "/output") {
		t.Fatalf("the node was asked %q, want the output route with the id held inside its segment", path)
	}
	if strings.Contains(path, "/terminals") {
		t.Fatalf("the traversal reached another route: %q", path)
	}
}
