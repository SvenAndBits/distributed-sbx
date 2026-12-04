package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func outputAPI(t *testing.T) (*httptest.Server, *oplog.Store) {
	t.Helper()
	api := nodeAPI(t, nil)
	store := &oplog.Store{Dir: filepath.Join(t.TempDir(), "output")}
	api.Node.UseOperationOutput(store)
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	return server, store
}

// sseEvent is one parsed frame off the stream: the id line, if any, and the
// decoded data.
type sseEvent struct {
	id    string
	name  string
	event protocol.OperationOutputEvent
}

// stream opens the operation's output as the hub would — bearer token,
// optional Last-Event-ID — and hands back a reader of parsed frames plus the
// response for its status.
func stream(t *testing.T, server *httptest.Server, path, lastID string) (*http.Response, func() sseEvent) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	scanner := bufio.NewScanner(resp.Body)
	next := func() sseEvent {
		t.Helper()
		var frame sseEvent
		var data string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if data == "" {
					continue
				}
				if err := json.Unmarshal([]byte(data), &frame.event); err != nil {
					t.Fatalf("decode %q: %v", data, err)
				}
				// The event name is what an EventSource dispatches on; it
				// must be the kind the data says.
				if frame.name != string(frame.event.Kind) {
					t.Fatalf("event name %q carries kind %q", frame.name, frame.event.Kind)
				}
				return frame
			case strings.HasPrefix(line, "id: "):
				frame.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				frame.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			}
		}
		t.Fatalf("the stream ended before the next event: %v", scanner.Err())
		return frame
	}
	return resp, next
}

const outputPath = "/topics/tpc_1/operations/opn_1/output"

// The stream replays what the file holds, then follows the producer live,
// and ends when the operation does — with the final partial line committed.
func TestTheOutputStreamReplaysThenFollows(t *testing.T) {
	t.Parallel()
	server, store := outputAPI(t)
	w, err := store.Start("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	w.Write([]byte("Cloning into 'widgets'...\nReceiving objects: 10%\r"))

	resp, next := stream(t, server, outputPath, "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, content-type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// A first connection has no id to resume from: it gets the bearings and
	// the whole retained view under their persisted ids.
	reset := next()
	if reset.id != "" || reset.event.Kind != protocol.OutputReset || reset.event.OperationID != "opn_1" ||
		reset.event.Earliest != 1 || reset.event.HighWater != 1 {
		t.Fatalf("first frame = %+v (id %q), want an unnumbered reset with earliest 1, high-water 1", reset.event, reset.id)
	}
	first := next()
	if first.id != "1" || first.event.Kind != protocol.OutputLine || first.event.Line != "Cloning into 'widgets'..." {
		t.Fatalf("replayed line = %+v (id %q)", first.event, first.id)
	}
	// The carriage return is still held: nothing after it has landed yet.

	w.Write([]byte("Receiving objects: 55%\rdone\n"))
	replace := next()
	if replace.id != "2" || replace.event.Kind != protocol.OutputReplace || replace.event.Line != "Receiving objects: 10%" {
		t.Fatalf("live replace = %+v (id %q)", replace.event, replace.id)
	}
	replace = next()
	if replace.id != "3" || replace.event.Kind != protocol.OutputReplace || replace.event.Line != "Receiving objects: 55%" {
		t.Fatalf("second live replace = %+v (id %q)", replace.event, replace.id)
	}
	line := next()
	if line.id != "4" || line.event.Kind != protocol.OutputLine || line.event.Line != "done" {
		t.Fatalf("live line = %+v (id %q)", line.event, line.id)
	}

	w.Write([]byte("no newline"))
	if err := w.Finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	last := next()
	if last.id != "5" || last.event.Line != "no newline" {
		t.Fatalf("final partial line = %+v (id %q)", last.event, last.id)
	}
	// The stream says it is complete, then ends.
	if end := next(); end.id != "" || end.event.Kind != protocol.OutputEnd || end.event.OperationID != "opn_1" {
		t.Fatalf("after the last line came %+v (id %q), want an unnumbered end", end.event, end.id)
	}
	if scanner := bufio.NewScanner(resp.Body); scanner.Scan() {
		t.Fatalf("the stream did not end with the operation: %q", scanner.Text())
	}

	// A client arriving after the end gets the view and the end, and no
	// stream to wait on.
	_, next = stream(t, server, outputPath, "5")
	if end := next(); end.event.Kind != protocol.OutputEnd {
		t.Fatalf("a late client got %+v, want the end straight after its replay", end.event)
	}
}

// Last-Event-ID resumes from a represented sequence without a reset, and a
// sequence the view no longer holds — an overwritten replace — resets with
// the complete view.
func TestLastEventIDResumesOrResets(t *testing.T) {
	t.Parallel()
	server, store := outputAPI(t)
	w, err := store.Start("tpc_1", "opn_1")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	w.Write([]byte("one\ntwo\n10%\r20%\rthree\n"))
	// Sequences: one=1, two=2, replace 10%=3, replace 20%=4, three=5.

	_, next := stream(t, server, outputPath, "2")
	resumed := next()
	if resumed.id != "5" || resumed.event.Line != "three" {
		t.Fatalf("resuming from 2 gave %+v (id %q), want line 5 with no reset", resumed.event, resumed.id)
	}

	_, next = stream(t, server, outputPath, "3")
	reset := next()
	if reset.event.Kind != protocol.OutputReset || reset.event.Earliest != 1 || reset.event.HighWater != 5 {
		t.Fatalf("resuming from an overwritten replace gave %+v, want a reset with bearings 1..5", reset.event)
	}
	if first := next(); first.id != "1" || first.event.Line != "one" {
		t.Fatalf("after the reset came %+v (id %q), want the view from its first line", first.event, first.id)
	}

	// The high-water mark itself, when it is the last committed line, needs
	// no reset and nothing more.
	_, next = stream(t, server, outputPath, "5")
	w.Write([]byte("four\n"))
	if e := next(); e.id != "6" || e.event.Line != "four" {
		t.Fatalf("resuming from the high-water mark gave %+v (id %q), want only the next line", e.event, e.id)
	}
}

// A topic with no output is 404; an operation a later one replaced is 410;
// and the route needs the node's token like every hub-facing route.
func TestOutputAnswersWhatItCannotStream(t *testing.T) {
	t.Parallel()
	server, store := outputAPI(t)

	answer := do(t, server, http.MethodGet, outputPath, nil)
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusNotFound {
		t.Fatalf("no output: status %d, want 404", answer.StatusCode)
	}

	if _, err := store.Start("tpc_1", "opn_2"); err != nil {
		t.Fatalf("start: %v", err)
	}
	answer = do(t, server, http.MethodGet, outputPath, nil)
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusGone {
		t.Fatalf("replaced operation: status %d, want 410", answer.StatusCode)
	}

	answer = doAs(t, server, "", http.MethodGet, "/topics/tpc_1/operations/opn_2/output", nil)
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without the token: status %d, want 401", answer.StatusCode)
	}
}
