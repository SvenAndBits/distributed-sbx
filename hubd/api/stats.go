package api

import (
	"net/http"
	"net/url"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// relayTopicStats streams one topic's live processes, listening ports, cpu and
// memory from its node to the watching client, as the node's own server-sent
// events. The hub authenticates topic access, states the topic's directory —
// which only it knows — and relays; nothing here is stored or
// logged.
//
// Nothing is persisted because there is nothing to persist: a reading is true
// for two seconds, and a client that was not watching has missed nothing it
// could act on. The durable half of a topic's dashboard is the lifecycle the
// hub already keeps.
//
// The stream rides the request's own context with no upstream timeout — it
// lives exactly as long as the watcher holds it open — and the node never ends
// it, so an end is the node going away or a cut, and the client's to retry.
func (a *API) relayTopicStats(w http.ResponseWriter, r *http.Request) {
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
		// The away answer, as the output stream gives it: what a topic is
		// doing right now can only be had from the machine doing it.
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{
			Error: "that topic's node is not connected — live stats are unavailable until it is",
		})

		return
	}

	// Escaped for the same reason the output relay escapes: the mux decodes an
	// encoded slash inside a segment, and a topicId carrying `..%2F` would
	// otherwise put the node credential behind an arbitrary GET.
	target := node.BaseURL + "/topics/" + url.PathEscape(topicID) +
		"/stats?dir=" + url.QueryEscape(topic.Dir)

	a.relayNodeStream(w, r, node, target, map[string]string{}, "topic-stats", nil)
}
