package api

import (
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The read side of durable topic lifecycle: the store's snapshot, translated
// to the wire. The browser reads Hubd only — this route is the status
// location a project-topic create answers with.

// lifecycleWire is a store snapshot as every client reads it.
func lifecycleWire(snap store.LifecycleSnapshot) protocol.TopicLifecycle {
	wire := protocol.TopicLifecycle{
		TopicID:     snap.TopicID,
		State:       protocol.LifecycleState(snap.State),
		Generation:  snap.Generation,
		Revision:    snap.Revision,
		Digest:      snap.Digest,
		ImageTag:    snap.ImageTag,
		BaseVersion: snap.BaseVersion,
		Profile:     profileWire(snap.Profile),
		Failure:     failureWire(snap.Failure),
	}
	if op := snap.Op; op != nil {
		wire.Operation = &protocol.LifecycleOperation{
			ID:         op.ID,
			Kind:       protocol.OperationKind(op.Kind),
			Origin:     protocol.LifecycleState(op.Origin),
			Status:     protocol.OperationStatus(op.Status),
			Generation: op.Generation,
			Phase:      op.Phase,
			Failure:    failureWire(op.Failure),
			Warnings:   op.Warnings,
		}
	}

	return wire
}

func failureWire(f *lifecycle.Failure) *protocol.LifecycleFailure {
	if f == nil {
		return nil
	}
	at, _ := time.Parse(time.RFC3339Nano, f.At)

	return &protocol.LifecycleFailure{
		Category:   protocol.FailureCategory(f.Category),
		Code:       f.Code,
		Message:    f.Message,
		Phase:      f.Phase,
		Retryable:  f.Retryable,
		At:         at,
		Generation: f.Generation,
		ReportSeq:  f.ReportSeq,
	}
}

// topicLifecycle serves GET /api/topics/{topicId}/lifecycle: one topic's
// durable lifecycle snapshot, ordered by its revision. A topic without a
// record answers 404 — absence is the honest state of a topic from before
// durable lifecycle, not an empty snapshot.
func (a *API) topicLifecycle(w http.ResponseWriter, r *http.Request) {
	topicID := r.PathValue("topicId")
	if _, found, err := a.Store.FindTopic(r.Context(), topicID); err != nil {
		a.fail(w, r, "could not read that topic", err)

		return
	} else if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})

		return
	}

	snap, found, err := a.Store.Lifecycle(r.Context(), topicID)
	if err != nil {
		a.fail(w, r, "could not read that topic's lifecycle", err)

		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "this topic has no lifecycle record"})

		return
	}

	auth.WriteJSON(w, http.StatusOK, lifecycleWire(snap))
}
