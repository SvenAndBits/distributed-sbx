package api

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
)

// relayNodeStream is the whole of what the hub does with a node's stream: it
// puts the request with the node's credential, crosses the node's status and
// content type back, and copies the bytes through as they arrive. Two streams
// ride it — an operation's output and a topic's stats. The optional refusal
// handler returns true after answering a status using the caller's own facts.
//
// what names the stream in the one log line this can produce, so an early end
// says which stream ended.
func (a *API) relayNodeStream(
	w http.ResponseWriter, r *http.Request, node nodes.Connected,
	target string, headers map[string]string, what string,
	refusal func(int) bool,
) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		auth.WriteJSON(w, http.StatusInternalServerError,
			auth.Problem{Error: "this server cannot stream"})

		return
	}

	forwarded, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "could not forward the request to the node"})

		return
	}
	for name, value := range headers {
		forwarded.Header.Set(name, value)
	}
	forwarded.Header.Set("Authorization", "Bearer "+node.Token)

	answer, err := nodes.HTTPClient(a.Client).Do(forwarded)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "could not reach that node: " + err.Error()})

		return
	}
	defer func() { _ = answer.Body.Close() }()
	// The output caller owns lifecycle readiness: a missing file while its
	// operation is pending is not the same answer as an expired log.
	if refusal != nil && refusal(answer.StatusCode) {
		return
	}

	// An unhandled refusal crosses with the node's status and body.
	if value := answer.Header.Get("Content-Type"); value != "" {
		w.Header().Set("Content-Type", value)
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(answer.StatusCode)

	// Flushed as it arrives: an event held in a buffer is an operator watching
	// something that has already moved on. The copy buffer is the whole of
	// what the hub ever holds.
	buffer := make([]byte, 4096)
	for {
		n, err := answer.Body.Read(buffer)
		if n > 0 {
			if _, err := w.Write(buffer[:n]); err != nil {
				// The watcher left; the node's stream closes with the body.
				return
			}
			flusher.Flush()
		}
		if err != nil {
			// EOF is the node's clean end; a cancelled context is the
			// watcher's. Neither is worth a warning.
			if !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
				a.log().Warn(what+" relay ended early",
					"node", node.Record.ID, "topic", r.PathValue("topicId"), "error", err)
			}

			return
		}
	}
}
