package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
)

// ErrNoTunnel reports that this node is not connected to its hub right now.
//
// Worth its own error because it is the ordinary state rather than a fault: a
// node dials again on its own, so a caller that meets this has something to say
// later rather than something to report now.
var ErrNoTunnel = errors.New("tunnel: this node has no connection to its hub")

// Uplink is a node's way to reach its hub, held across reconnections.
//
// A tunnel is one socket and one socket does not last: it drops, and the node
// dials again. Anything holding a connection to the hub would therefore be
// holding a dead one, so what is held is this — it outlives any single tunnel
// and points at whichever one is up.
//
// It is shaped to be an http.Transport's DialContext, so the thing above it is
// an ordinary http.Client addressing an ordinary URL. The address is ignored:
// a stream on this socket goes to the hub that owns it and nowhere else, which
// is the same reason nothing has to authenticate.
type Uplink struct {
	current atomic.Pointer[mux]

	changesMu sync.Mutex
	changes   map[chan struct{}]struct{}

	// first is closed the first time a tunnel is held, and never reopened: it
	// is "this node has reached its hub at least once", not "it is reachable
	// now". Connected answers the second question, and a caller that needs a
	// live socket asks that one. The channel is made lazily because the zero
	// Uplink is the one every caller builds.
	makeFirst sync.Once
	closeOnce sync.Once
	first     chan struct{}
}

// DialContext opens a stream to the hub.
func (u *Uplink) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	m := u.current.Load()
	if m == nil {
		return nil, ErrNoTunnel
	}

	return m.dial(ctx)
}

// Connected reports whether there is a tunnel to dial through.
func (u *Uplink) Connected() bool { return u.current.Load() != nil }

// SubscribeConnectionChanges broadcasts future tunnel installation/removal to
// each subscriber independently. Subscribe before inspecting current state or
// sending initial work. Edges coalesce per subscriber, never across workers.
// The caller must unsubscribe when its worker exits; no goroutine is retained.
func (u *Uplink) SubscribeConnectionChanges() (<-chan struct{}, func()) {
	u.changesMu.Lock()
	defer u.changesMu.Unlock()
	if u.changes == nil {
		u.changes = make(map[chan struct{}]struct{})
	}
	ch := make(chan struct{}, 1)
	u.changes[ch] = struct{}{}
	return ch, func() { u.changesMu.Lock(); defer u.changesMu.Unlock(); delete(u.changes, ch) }
}

func (u *Uplink) changed() {
	u.changesMu.Lock()
	defer u.changesMu.Unlock()
	for ch := range u.changes {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// WaitConnected blocks until this uplink has held a tunnel, or until ctx ends
// — a synchronisation point rather than a poll, so a caller whose work needs
// the hub waits for the socket instead of guessing how long it takes.
//
// It answers on the first tunnel and every one after it, including a socket
// that has since dropped: what it promises is that the hub has been reached,
// not that a dial will succeed now. The one caller is the startup sandbox reap
// (node.ReapUnclaimedSandboxes), which needs the hub's answer before it may
// delete anything and simply gets no answer, and reaps nothing, if the tunnel
// dropped again in between.
func (u *Uplink) WaitConnected(ctx context.Context) error {
	select {
	case <-u.firstTunnel():
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for a tunnel to the hub: %w", ctx.Err())
	}
}

// firstTunnel is the channel closed when a tunnel is first held, made on
// whichever side reaches it first.
func (u *Uplink) firstTunnel() chan struct{} {
	u.makeFirst.Do(func() { u.first = make(chan struct{}) })

	return u.first
}

// hold makes m the tunnel this uplink dials through, and hands back the
// function that stops it being — which the serving goroutine defers.
//
// CompareAndSwap on the way out rather than a plain clear: a socket that
// dropped while its replacement was already up must not take the replacement
// down with it.
func (u *Uplink) hold(m *mux) func() {
	u.current.Store(m)
	u.closeOnce.Do(func() { close(u.firstTunnel()) })
	u.changed()

	return func() {
		if u.current.CompareAndSwap(m, nil) {
			u.changed()
		}
	}
}
