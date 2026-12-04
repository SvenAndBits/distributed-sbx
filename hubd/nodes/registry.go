// Package nodes is the hub's live view of its fleet: which nodes are connected
// right now, how to reach them, and how the connection was made in the first
// place.
//
// The store says which nodes exist. This says which of them the hub can talk to
// this second, which is a different question with a different lifetime — a
// connection does not survive a restart, so a record of one that claimed to
// would be a lie.
package nodes

import (
	"context"
	"fmt"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// Connected is a node the hub can reach right now, and how.
type Connected struct {
	Record store.Node
	// InstanceID identifies the daemon process behind this connection. It stays
	// the same across tunnel reconnects and changes only when the daemon starts.
	InstanceID string

	// BaseURL is where the node's API answers, scheme and authority, with no
	// trailing slash.
	//
	// For a node that dialled in this is a loopback address on the port its
	// tunnel listens on, and everything above this layer makes an ordinary HTTP
	// request to it and never learns a tunnel exists. For a node the operator
	// configured it is that node's own address. The point of keeping it as a
	// URL rather than a port is that those two cases then differ nowhere else.
	BaseURL string

	// Token is the bearer token that node's API expects, as the node reported
	// it when it connected.
	//
	// It lives here rather than in the store because that is exactly as long as
	// it is true: the node mints a new one every time it starts, and a stored
	// copy would only ever be a stale one. It is also why nothing that reaches
	// a browser is built from this type.
	Token string
}

// connection is a Connected plus the thing that makes it one.
type connection struct {
	Connected

	tunnel *tunnel.Listener
}

// Registry is which nodes are connected, and where to reach them.
//
// The zero value is not usable; call NewRegistry.
type Registry struct {
	mu          sync.RWMutex
	connections map[string]connection
}

func NewRegistry() *Registry {
	return &Registry{connections: make(map[string]connection)}
}

// Connect registers a node's tunnel, replacing any earlier one.
//
// A node that reconnects before the hub noticed the old socket was dead — after
// a network partition, say — would otherwise leave a listener behind that
// nothing can reach.
func (r *Registry) Connect(record store.Node, listener *tunnel.Listener, token, instanceID string) {
	r.Disconnect(record.ID)

	r.mu.Lock()
	defer r.mu.Unlock()

	r.connections[record.ID] = connection{
		Connected: Connected{
			Record:     record,
			BaseURL:    fmt.Sprintf("http://127.0.0.1:%d", listener.Port()),
			Token:      token,
			InstanceID: instanceID,
		},
		tunnel: listener,
	}
}

// Disconnect drops a node's tunnel and closes its listener. Unknown ids are
// fine: a node whose socket failed during the handshake was never registered.
func (r *Registry) Disconnect(id string) {
	r.mu.Lock()
	existing, ok := r.connections[id]
	delete(r.connections, id)
	r.mu.Unlock()

	if !ok {
		return
	}

	// Outside the lock: closing a listener waits for the goroutines serving its
	// streams, and holding the registry shut for that long would stall every
	// request to every other node.
	_ = existing.tunnel.Close()
}

// DisconnectConnection drops a node only when the supplied connection is
// still current. Reconciliation uses it so a failed old tunnel cannot close a
// newer reconnect that replaced it while the inventory request was in flight.
func (r *Registry) DisconnectConnection(node Connected) bool {
	r.mu.Lock()
	existing, ok := r.connections[node.Record.ID]
	current := ok && existing.BaseURL == node.BaseURL
	if current {
		delete(r.connections, node.Record.ID)
	}
	r.mu.Unlock()

	if !current {
		return false
	}
	_ = existing.tunnel.Close()
	return true
}

// DisconnectTunnel drops a node's tunnel only if it is still the one given, and
// reports whether it was.
//
// It is what the end of a socket calls. The socket that ends is not necessarily
// the current one: a node that reconnected before the hub noticed the old
// socket was dead is already registered under the same id, and an unconditional
// disconnect would have the dead socket close the live tunnel.
func (r *Registry) DisconnectTunnel(id string, listener *tunnel.Listener) bool {
	r.mu.Lock()
	existing, ok := r.connections[id]
	current := ok && existing.tunnel == listener
	if current {
		delete(r.connections, id)
	}
	r.mu.Unlock()

	if !current {
		return false
	}

	_ = existing.tunnel.Close()

	return true
}

// Get is where to reach a node, or false if it is not connected.
func (r *Registry) Get(id string) (Connected, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	existing, ok := r.connections[id]

	return existing.Connected, ok
}

// WithConnection runs a local state transition only while this exact connection
// is current. Replacement/disconnect waits for the callback to finish. The
// callback must not call the registry, acquire an API node gate, or perform node
// I/O; its lock order is registry read lock, then store transaction. The caller's
// context is passed directly to the callback for the guarded store operation.
func (r *Registry) WithConnection(ctx context.Context, node Connected, apply func(context.Context) error) (bool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	current, ok := r.connections[node.Record.ID]
	// The caller's daemon and connection must both still be selected at commit.
	if !ok || current.InstanceID != node.InstanceID || current.BaseURL != node.BaseURL {
		return false, nil
	}
	return true, apply(ctx)
}

// List is every connected node, in no particular order.
func (r *Registry) List() []Connected {
	r.mu.RLock()
	defer r.mu.RUnlock()

	live := make([]Connected, 0, len(r.connections))
	for _, existing := range r.connections {
		live = append(live, existing.Connected)
	}

	return live
}

// CloseAll closes every tunnel. The hub calls it on the way down.
func (r *Registry) CloseAll() {
	r.mu.Lock()
	connections := r.connections
	r.connections = make(map[string]connection)
	r.mu.Unlock()

	for _, existing := range connections {
		_ = existing.tunnel.Close()
	}
}
