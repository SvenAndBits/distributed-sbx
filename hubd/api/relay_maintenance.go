package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

type retryGuestRelayRequest struct {
	ExpectedRevision uint64 `json:"expectedRevision"`
}

// retryGuestRelay queues proxy-only maintenance under the operator's revision
// fence. It cannot start a stopped VM or replace another lifecycle operation.
func (a *API) retryGuestRelay(w http.ResponseWriter, r *http.Request) {
	var req retryGuestRelayRequest
	if !read(w, r, &req) {
		return
	}
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read relay topic", err)
		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})
		return
	}
	snapshot, found, err := a.Store.Lifecycle(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read armed relay", err)
		return
	}
	_, connected := a.Nodes.Get(topic.NodeID)
	// The caller cannot wake a VM or borrow stale authority from another boot.
	if !found || !connected || snapshot.ArmedRelay.Relay == nil || len(snapshot.ArmedRelay.Leases) == 0 || snapshot.ArmedRelay.Generation != snapshot.Generation {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "no ready connected guest relay"})
		return
	}
	if err := a.Store.CheckEnvironmentReady(r.Context(), topic.ID); err != nil {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "sandbox is not available for relay maintenance"})
		return
	}
	accepted, err := a.Store.IntendLifecycle(r.Context(), topic.ID, lifecycle.KindRearmRelay, store.NewID("opn"), req.ExpectedRevision)
	if err != nil {
		if errors.Is(err, store.ErrStaleRevision) || errors.Is(err, lifecycle.ErrActiveOperation) || errors.Is(err, lifecycle.ErrIllegalTransition) {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: err.Error()})
			return
		}
		a.fail(w, r, "could not retry relay", err)
		return
	}
	auth.WriteJSON(w, http.StatusAccepted, lifecycleWire(accepted))
	a.KickDrain(r.Context())
}

const (
	relayMaintenanceEvery = time.Minute
	relayLeafRenewBefore  = 45 * 24 * time.Hour
)

// StartRelayMaintenance keeps long-lived guests' leaves valid even when no hub
// window is open. Stop joins this worker before closing the store.
func (a *API) StartRelayMaintenance(parent context.Context) {
	halt, going := a.beginDraining()
	if !going {
		return
	}
	go func() {
		defer a.drains.Done()
		ticker := time.NewTicker(relayMaintenanceEvery)
		defer ticker.Stop()
		for {
			select {
			case <-halt:
				return
			case <-parent.Done():
				return
			case <-ticker.C:
			}
			ctx, cancel := context.WithTimeout(parent, drainTimeout)
			if err := a.maintainGuestRelays(ctx); err != nil {
				a.log().Warn("could not maintain guest relays", "error", err)
			}
			cancel()
		}
	}()
}

func (a *API) maintainGuestRelays(ctx context.Context) error {
	topics, err := a.Store.Topics(ctx)
	if err != nil {
		return fmt.Errorf("read relay maintenance topics: %w", err)
	}
	if err := a.observeGuestRelays(ctx, topics); err != nil {
		return err
	}
	for _, topic := range topics {
		if _, connected := a.Nodes.Get(topic.NodeID); !connected {
			continue
		}
		if _, err := a.queueRelayRearm(ctx, topic.ID, false); err != nil {
			return err
		}
	}
	a.KickDrain(ctx)
	return nil
}

func (a *API) queueRelayRearm(ctx context.Context, topicID string, reconnected bool) (bool, error) {
	snapshot, found, err := a.Store.Lifecycle(ctx, topicID)
	if err != nil {
		return false, fmt.Errorf("read relay maintenance lifecycle: %w", err)
	}
	// Maintenance cannot wake stopped guests or compete with operator intent.
	if !found || snapshot.State != lifecycle.StateReady || snapshot.ArmedRelay.Relay == nil || len(snapshot.ArmedRelay.Leases) == 0 {
		return false, nil
	}
	if snapshot.Op != nil && (snapshot.Op.Status == lifecycle.StatusAccepted || snapshot.Op.Status == lifecycle.StatusRunning) {
		return false, nil
	}
	due := reconnected || snapshot.RelayProxy != nil && !snapshot.RelayProxy.Up
	if snapshot.ArmedRelay.Relay.Scheme == "https" {
		expiry, err := time.Parse(time.RFC3339Nano, snapshot.ArmedRelay.LeafExpiresAt)
		if err != nil {
			return false, fmt.Errorf("read armed guest leaf expiry: %w", err)
		}
		due = due || !expiry.After(a.now().Add(relayLeafRenewBefore))
	}
	if !due {
		return false, nil
	}
	_, err = a.Store.IntendLifecycle(ctx, topicID, lifecycle.KindRearmRelay, store.NewID("opn"), snapshot.Revision)
	// An operator or progress report won the revision fence; the next pass
	// reevaluates that state rather than retrying over the newer intent.
	if errors.Is(err, store.ErrStaleRevision) || errors.Is(err, lifecycle.ErrActiveOperation) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("queue guest relay re-arm: %w", err)
	}
	return true, nil
}
