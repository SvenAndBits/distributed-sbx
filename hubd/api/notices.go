package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Notices: what a node wants the operator told about that failed no operation
// of its own. The node reports them over its own tunnel (recordNotice), the
// hub keeps them, the operator reads them where they look — a topic or a
// node — and dismisses them one by one. Nothing here auto-hides: a notice
// leaves when the operator dismisses it, when the node says it cleared, or
// when the hub knows it cannot hold any more — the topic restarted
// (resetTopic), the node reconnected (NodeConnected).

// NoticeView is one open notice as the hub shows it.
type NoticeView struct {
	ID      string    `json:"id"`
	NodeID  string    `json:"nodeId"`
	TopicID string    `json:"topicId,omitempty"`
	Source  string    `json:"source"`
	Key     string    `json:"key"`
	Title   string    `json:"title"`
	Detail  string    `json:"detail,omitempty"`
	Count   int       `json:"count"`
	FirstAt time.Time `json:"firstAt"`
	LastAt  time.Time `json:"lastAt"`
}

// NoticesResponse is a list that is never null on the wire.
type NoticesResponse struct {
	Notices []NoticeView `json:"notices"`
}

func noticeViews(notices []store.Notice) NoticesResponse {
	views := make([]NoticeView, 0, len(notices))
	for _, n := range notices {
		views = append(views, NoticeView{
			ID: n.ID, NodeID: n.NodeID, TopicID: n.TopicID,
			Source: n.Source, Key: n.Key, Title: n.Title, Detail: n.Detail, Count: n.Count,
			FirstAt: n.FirstAt, LastAt: n.LastAt,
		})
	}

	return NoticesResponse{Notices: views}
}

// recordNotice takes one notice from the node it is about. The scope is
// checked against what the node runs: a topic id names a topic on this node.
// What the report says is stored as said.
func (a *API) recordNotice(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	var notice protocol.Notice
	if !read(w, r, &notice) {
		return
	}
	// Reconnect cleanup holds this gate before the new tunnel is registered.
	// Replayed conditions must commit after cleanup, not be erased by it.
	gate := a.gate(nodeID)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	// A request whose tunnel ended while it waited cannot publish stale state
	// into a replacement connection's notice context.
	if r.Context().Err() != nil {
		return
	}
	if notice.Source == "" || notice.Key == "" || (notice.Title == "" && !notice.Cleared) {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "notice requires source and key; title is required unless the notice is cleared"})
		return
	}
	if notice.TopicID != "" {
		topic, found, err := a.Store.FindTopic(r.Context(), notice.TopicID)
		if err != nil {
			a.fail(w, r, "could not read that topic", err)
			return
		}
		if !found || topic.NodeID != nodeID {
			// As for a denial: a topic this node does not run is answered
			// like one that does not exist, so a probe learns nothing.
			auth.WriteJSON(w, http.StatusNotFound,
				auth.Problem{Error: "no such topic on this node"})
			return
		}
	}
	if err := a.Store.RecordNotice(r.Context(), nodeID, notice); err != nil {
		a.fail(w, r, "could not record that notice", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// topicNotices is what an operator looking at one topic sees: the topic's
// own and the node-level ones of the node it runs on.
func (a *API) topicNotices(w http.ResponseWriter, r *http.Request) {
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read that topic", err)
		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})
		return
	}
	notices, err := a.Store.TopicNotices(r.Context(), topic.NodeID, topic.ID)
	if err != nil {
		a.fail(w, r, "could not read that topic's notices", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, noticeViews(notices))
}

// nodeNotices is what is open about the node itself.
func (a *API) nodeNotices(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("nodeId")
	node, err := a.Store.Node(r.Context(), nodeID)
	if err != nil {
		a.fail(w, r, "could not read that node", err)
		return
	}
	if node == nil {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such node"})
		return
	}
	notices, err := a.Store.NodeNotices(r.Context(), nodeID)
	if err != nil {
		a.fail(w, r, "could not read that node's notices", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, noticeViews(notices))
}

// dismissNotice is the operator saying they have seen this one. Per hub, not
// per operator: the hub has one operator's worth of state, and a notice
// dismissed is dismissed for everyone looking.
func (a *API) dismissNotice(w http.ResponseWriter, r *http.Request) {
	err := a.Store.DismissNotice(r.Context(), r.PathValue("noticeId"))
	if errors.Is(err, store.ErrUnknownNotice) {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such open notice"})
		return
	}
	if err != nil {
		a.fail(w, r, "could not dismiss that notice", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
