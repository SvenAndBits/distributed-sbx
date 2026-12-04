package api

import (
	"net/http"
	"net/url"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
)

// relayOperationOutput streams one operation's preparation and build
// diagnostics from the topic's node to the watching client, as the node's own
// server-sent events — the hub authenticates topic access and relays, and
// that is all it does. Nothing here is stored, buffered beyond the copy in
// flight, or logged: setup output can carry credentials, which is the design's
// reason the hub persists lifecycle facts and never output bytes.
//
// The stream rides the request's own context with no upstream timeout — it
// lives exactly as long as the watcher holds it open. Resuming is the node's
// business: the Last-Event-ID the client sends crosses to the node, whose
// replay-or-reset answer crosses back untouched.
// A missing log for the current accepted/running operation answers 202: the
// node has not opened it yet. Host preparation normally has no log and answers
// 204 once settled. Missing sandbox logs and replaced operations remain final.
func (a *API) relayOperationOutput(w http.ResponseWriter, r *http.Request) {
	topicID := r.PathValue("topicId")
	topic, found, err := a.Store.FindTopic(r.Context(), topicID)
	if err != nil {
		a.fail(w, r, "could not read that topic", err)

		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})

		return
	}

	node, connected := a.Nodes.Get(topic.NodeID)
	if !connected {
		// The design's away answer: the durable lifecycle stays readable from
		// the hub's own store; the output bytes live on the node alone, so
		// while it is away they are not to be had.
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{
			Error: "that topic's node is not connected — operation output is unavailable until it is",
		})

		return
	}
	// Classify absence using facts from before the node reads its file. A
	// terminal report can overtake that response after the log is created;
	// it must not turn an earlier missing-file observation into a final one.
	snapshot, found, err := a.Store.Lifecycle(r.Context(), topicID)
	if err != nil {
		a.fail(w, r, "could not read that topic's lifecycle", err)
		return
	}

	// Escaped, because the mux decodes an encoded slash inside a segment: an
	// operationId carrying `..%2F` would otherwise walk out of the output
	// route and put the node credential behind an arbitrary GET.
	target := node.BaseURL + "/topics/" + url.PathEscape(topicID) +
		"/operations/" + url.PathEscape(r.PathValue("operationId")) + "/output"
	headers := map[string]string{}
	if lastID := r.Header.Get("Last-Event-ID"); lastID != "" {
		headers["Last-Event-ID"] = lastID
	}

	a.relayNodeStream(w, r, node, target, headers, "operation-output", func(status int) bool {
		// The node's disk may still hold the previous operation, or no file
		// at all, while the hub already holds the next accepted operation.
		if status != http.StatusNotFound && status != http.StatusGone {
			return false
		}
		// A caller asking for an old or unknown operation still gets the
		// node's final refusal; only the current operation can be pending.
		if !found || snapshot.Op == nil || snapshot.Op.ID != r.PathValue("operationId") {
			return false
		}
		if snapshot.Op.Status == lifecycle.StatusAccepted || snapshot.Op.Status == lifecycle.StatusRunning {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusAccepted)
			return true
		}
		return false
	})
}
