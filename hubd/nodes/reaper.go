package nodes

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// Forgetting nodes that are never coming back.
//
// A hub that remembers every machine that ever enrolled ends up a list of
// ghosts, and a list nobody trusts is worse than a short one. So a node the hub
// has not heard from in a long time is dropped, along with its credential —
// which is the security half of the same act: a laptop that was enrolled once
// and thrown away should not still hold a key to the hub.
//
// A connected node is never reaped, whatever its record says. LastSeenAt is
// written when a node's tunnel ends, so a node that has held one socket open
// for two months has an old timestamp and a live tunnel; the tunnel is the
// truth.

const (
	// DefaultTTL is how long a node may be gone before the hub forgets it.
	DefaultTTL = 30 * 24 * time.Hour

	// ReapInterval is how often to look. Rarely: nothing here is urgent.
	ReapInterval = time.Hour
)

// timeFormat is the store's timestamp format. Cutoffs are compared as strings
// in SQL, so this has to be the same fixed-width format the store writes.
const timeFormat = "2006-01-02T15:04:05.000Z07:00"

// Reaper forgets nodes nobody has heard from.
type Reaper struct {
	Store    *store.Store
	Registry *Registry

	// TTL is how long a node may be unseen. Zero means DefaultTTL.
	TTL time.Duration

	Logger *slog.Logger

	// Now is what the reaper calls the time. Nil means time.Now. A test says
	// when, so that what it asserts is the rule rather than how fast the clock
	// happened to tick between enrolling a node and looking at it.
	Now func() time.Time
	// OnForget invalidates ephemeral grants alongside a reaped durable identity.
	OnForget func(context.Context, string)
}

// Once makes a single pass and returns the nodes it forgot.
func (r *Reaper) Once(ctx context.Context) ([]string, error) {
	ttl := r.TTL
	if ttl == 0 {
		ttl = DefaultTTL
	}

	now := time.Now
	if r.Now != nil {
		now = r.Now
	}

	cutoff := now().Add(-ttl).UTC().Format(timeFormat)

	connected := map[string]bool{}
	for _, node := range r.Registry.List() {
		connected[node.Record.ID] = true
	}

	reaped, err := r.Store.ReapNodes(ctx, cutoff, connected)
	if err != nil {
		return nil, fmt.Errorf("reap nodes: %w", err)
	}
	if r.OnForget != nil {
		for _, id := range reaped {
			r.OnForget(ctx, id)
		}
	}

	return reaped, nil
}

// Run makes a pass every ReapInterval until the context ends. It makes no pass
// on the way in: a hub that has just started has nothing new to say about a
// node it has not had a chance to hear from yet.
func (r *Reaper) Run(ctx context.Context) {
	log := r.Logger
	if log == nil {
		log = slog.Default()
	}

	ticker := time.NewTicker(ReapInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reaped, err := r.Once(ctx)
			if err != nil {
				log.Warn("could not reap stale nodes", "err", err)

				continue
			}
			if len(reaped) > 0 {
				log.Info("forgot nodes nobody has heard from",
					"count", len(reaped), "nodes", reaped)
			}
		}
	}
}
