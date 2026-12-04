package api

import (
	"context"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func (a *API) fleetRequests(w http.ResponseWriter, r *http.Request) {
	requests, err := a.Store.FleetRequests(r.Context())
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	live := []store.FleetRequest{}
	for _, request := range requests {
		a.fleetMu.Lock()
		wait := a.fleetPending[request.ID]
		a.fleetMu.Unlock()
		// Caller validation: persisted attempts without live sockets are not approvable.
		if !wait.live() {
			continue
		}
		socket := wait.socket
		socket.mu.Lock()
		node, connected := a.Nodes.Get(socket.node.Record.ID)
		current := !socket.closed && connected && node.InstanceID == socket.node.InstanceID && node.BaseURL == socket.node.BaseURL
		socket.mu.Unlock()
		if current {
			live = append(live, request)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, struct {
		Requests []store.FleetRequest `json:"requests"`
	}{Requests: live})
}

func (a *API) fleetDecision(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Decision string `json:"decision"`
	}
	if !readSSH(w, r, &asked, maxBody) {
		return
	}
	// Caller validation: decisions have a fixed duration and a closed vocabulary.
	if asked.Decision != "once" && asked.Decision != "timed" && asked.Decision != "topic" && asked.Decision != "deny" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Fleet decision must be once, timed, topic or deny"})
		return
	}
	id := r.PathValue("requestId")
	a.fleetMu.Lock()
	wait := a.fleetPending[id]
	a.fleetMu.Unlock()
	if !wait.live() {
		a.fleetFailure(w, r, store.ErrFleetRequestGone)
		return
	} // Caller validation: no live wait means no decision.
	// Caller validation: cancellation of either HTTP request must cancel the
	// connection-guarded SQLite transaction, including while its writer is busy.
	ctx, cancel := context.WithCancel(r.Context())
	watchStopped := make(chan struct{})
	go func() {
		defer close(watchStopped)
		select {
		case <-wait.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer func() { cancel(); <-watchStopped }()
	socket := wait.socket
	socket.mu.Lock()
	defer socket.mu.Unlock()
	if socket.closed || !wait.live() || ctx.Err() != nil {
		a.fleetFailure(w, r, store.ErrFleetRequestGone)
		return
	} // Caller validation: closed attempts cannot acquire permits.
	current, err := a.Nodes.WithConnection(ctx, socket.node, func(ctx context.Context) error {
		return a.Store.DecideFleetRequest(ctx, socket.authority, id, asked.Decision, wait.live)
	})
	// A cancelled transaction is a withdrawn request, not an operator-facing
	// database failure. A completed commit stays successful if cancellation arrives
	// afterwards; it must not be reported as rolled back or refunded.
	if !current || err != nil && (!wait.live() || ctx.Err() != nil) {
		err = store.ErrFleetRequestGone
	}
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	a.WakeFleetRequests()
	w.WriteHeader(http.StatusNoContent)
}
