package oplog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Serve streams one operation's output as server-sent events: the retained
// view first, then live events until the operation finishes or the client
// leaves. `Last-Event-ID` resumes from a sequence the view still
// represents; any other — overwritten, evicted, unknown — gets the
// unnumbered reset event with the view's bearings and then the whole view.
// A read never advances the sequence.
//
// The answers a stream cannot be: 404 for a topic with no output, 410 for
// an operation a later one replaced.
func (s *Store) Serve(w http.ResponseWriter, r *http.Request, topicID, operationID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "this server cannot stream", http.StatusInternalServerError)
		return
	}

	// Followed before the file is read, so nothing that lands between the
	// two is missed; what the follow delivers twice, the sequence filters.
	sub := s.Follow(topicID, operationID)
	view, err := s.Read(topicID, operationID)
	if err != nil {
		if sub != nil {
			sub.Close()
		}
		switch {
		case errors.Is(err, ErrNoOutput):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, ErrReplaced):
			http.Error(w, err.Error(), http.StatusGone)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	lastID, _ := strconv.ParseUint(r.Header.Get("Last-Event-ID"), 10, 64)
	sent := replay(w, view, lastID)
	if view.Finished || sub == nil {
		// Nothing more will come: say so, rather than let the client mistake
		// the end for a dropped connection and reconnect forever.
		writeEvent(w, end(view.OperationID))
		flusher.Flush()
		if sub != nil {
			sub.Close()
		}
		return
	}
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			sub.Close()
			return
		case e, open := <-sub.C:
			if !open {
				if !sub.Lagged() {
					// The operation finished: the stream is complete.
					writeEvent(w, end(view.OperationID))
					flusher.Flush()
					return
				}
				// Fell behind the producer. Re-read the file and start the
				// client over from a reset, the way a reconnect would.
				sub = s.Follow(topicID, operationID)
				view, err = s.Read(topicID, operationID)
				if err != nil {
					return
				}
				sent = replay(w, view, 0)
				if sub == nil {
					writeEvent(w, end(view.OperationID))
					flusher.Flush()
					return
				}
				flusher.Flush()
				continue
			}
			if e.Seq <= sent {
				continue
			}
			writeEvent(w, e)
			sent = e.Seq
			flusher.Flush()
		}
	}
}

// replay writes the view from lastID on, or a reset and the whole view when
// lastID is not one the view can resume from, and answers with the highest
// sequence the client now has.
func replay(w http.ResponseWriter, view View, lastID uint64) uint64 {
	events := view.After(lastID)
	if !view.Represented(lastID) {
		writeEvent(w, protocol.OperationOutputEvent{
			OperationID: view.OperationID, Kind: protocol.OutputReset,
			Earliest: view.Earliest, HighWater: view.HighWater,
		})
		events = view.Events
	}
	for _, e := range events {
		writeEvent(w, e)
	}
	return view.HighWater
}

func end(operationID string) protocol.OperationOutputEvent {
	return protocol.OperationOutputEvent{OperationID: operationID, Kind: protocol.OutputEnd}
}

// writeEvent frames one event: the sequence as the id (none on a reset),
// the kind as the event name, the JSON as the data. A write that fails is a
// client that left, which the request context reports on the next turn.
func writeEvent(w http.ResponseWriter, e protocol.OperationOutputEvent) {
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	if e.Seq > 0 {
		_, _ = fmt.Fprintf(w, "id: %d\n", e.Seq)
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Kind, data)
}
