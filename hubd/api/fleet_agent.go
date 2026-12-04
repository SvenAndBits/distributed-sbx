package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func (a *API) fleetConfig(w http.ResponseWriter, r *http.Request) {
	node, ok := a.fleetNode(w, r)
	if !ok {
		return
	}
	var asked fleet.ConfigRequest
	if !readSSH(w, r, &asked, maxBody) {
		return
	}
	var targets []fleet.Target
	current, err := a.Nodes.WithConnection(r.Context(), node, func(ctx context.Context) error {
		var err error
		targets, err = a.Store.FleetConfig(ctx, store.FleetAuthority{NodeID: node.Record.ID, TopicID: asked.TopicID, Generation: asked.Generation, ConnectionID: node.BaseURL})
		if err != nil {
			return fmt.Errorf("read Fleet config on the current connection: %w", err)
		}
		return nil
	})
	if !current {
		err = store.ErrFleetDenied
	}
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleet.ConfigResponse{Targets: targets})
}

// The fleet DTOs are agent operations, not an SSH transport. The trusted
// node derives topic/generation/boot from the topic socket, never local client
// claims. Every local accepted socket gets one open and one close. No authority
// or signature is cached on the node. A failed sign RPC must fail that attempt.
type fleetSocket struct {
	mu        sync.Mutex
	node      nodes.Connected
	authority store.FleetAuthority
	binding   sshkeys.FleetSessionBinding
	closed    bool
	busy      bool
	done      chan struct{}
	wake      chan struct{}
}

type fleetWait struct {
	socket *fleetSocket
	done   <-chan struct{}
}

func (wait *fleetWait) live() bool {
	// Caller validation: an absent or cancelled HTTP wait cannot receive approval.
	if wait == nil {
		return false
	}
	select {
	case <-wait.done:
		return false
	default:
		return true
	}
}

type fleetReportingConnection struct{}

// ReportsForConnection is the report handler for one authenticated tunnel.
// Enrollment must wrap this with its existing Reporting/ReportingInstance
// middleware. Passing the immutable connection here, rather than looking it up
// when a request arrives, fences old tunnels on same-instance reconnects.
func (a *API) ReportsForConnection(node nodes.Connected) http.Handler {
	next := a.Reports()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), fleetReportingConnection{}, node)))
	})
}

// fleetNode deliberately has no Git registration/reconciliation barrier.
func (a *API) fleetNode(w http.ResponseWriter, r *http.Request) (nodes.Connected, bool) {
	id, reported := nodes.Reporting(r.Context())
	instance, hasInstance := nodes.ReportingInstance(r.Context())
	node, connected := a.Nodes.Get(id)
	reportedConnection, hasConnection := r.Context().Value(fleetReportingConnection{}).(nodes.Connected)
	// Caller validation: only the current authenticated daemon's tunnel may call.
	if !reported || !hasInstance || instance == "" || !connected || node.InstanceID != instance || !hasConnection || reportedConnection.Record.ID != id || reportedConnection.InstanceID != instance || reportedConnection.BaseURL != node.BaseURL {
		a.fleetFailure(w, r, store.ErrFleetDenied)
		return nodes.Connected{}, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return node, true
}

func (a *API) fleetOpen(w http.ResponseWriter, r *http.Request) {
	node, ok := a.fleetNode(w, r)
	if !ok {
		return
	}
	var asked fleet.OpenRequest
	if !readSSH(w, r, &asked, maxBody) {
		return
	}
	authority := store.FleetAuthority{NodeID: node.Record.ID, TopicID: asked.TopicID, ConnectionID: node.BaseURL, Generation: asked.Generation, Binding: asked.Binding}
	socket := &fleetSocket{node: node, authority: authority, done: make(chan struct{}), wake: make(chan struct{}, 1)}
	id := rand.Text()
	current, err := a.Nodes.WithConnection(r.Context(), node, func(ctx context.Context) error {
		if err := a.Store.ValidateFleetAuthority(ctx, authority); err != nil {
			return fmt.Errorf("open Fleet socket on the current connection: %w", err)
		}
		a.fleetMu.Lock()
		defer a.fleetMu.Unlock()
		// Caller validation: shutdown cannot acquire new socket authority.
		if a.fleetStopped {
			return store.ErrFleetRequestGone
		}
		if a.fleetSockets == nil {
			a.fleetSockets = make(map[string]*fleetSocket)
		}
		a.fleetSockets[id] = socket
		return nil
	})
	if !current {
		err = store.ErrFleetDenied
	}
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, fleet.OpenResponse{SocketID: id})
}

func (a *API) fleetSocket(w http.ResponseWriter, r *http.Request, id string) (*fleetSocket, bool) {
	node, ok := a.fleetNode(w, r)
	if !ok {
		return nil, false
	}
	a.fleetMu.Lock()
	socket := a.fleetSockets[id]
	a.fleetMu.Unlock()
	// Caller validation: IDs are scoped to both the daemon instance and connection.
	if socket == nil || socket.node.Record.ID != node.Record.ID || socket.node.InstanceID != node.InstanceID || socket.node.BaseURL != node.BaseURL {
		a.fleetFailure(w, r, store.ErrFleetDenied)
		return nil, false
	}
	return socket, true
}

func (a *API) fleetBind(w http.ResponseWriter, r *http.Request) {
	var asked fleet.BindRequest
	if !readSSH(w, r, &asked, sshSignBodyLimit) {
		return
	}
	socket, ok := a.fleetSocket(w, r, asked.SocketID)
	if !ok {
		return
	}
	binding, err := sshkeys.ValidateFleetSessionBind(asked.Data)
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	socket.mu.Lock()
	defer socket.mu.Unlock()
	// Caller validation: a direct socket binds exactly once and cannot rebind/forward.
	if socket.closed || socket.busy || len(socket.binding.SessionID) != 0 {
		a.fleetFailure(w, r, sshkeys.ErrFleetSessionBind)
		return
	}
	current, err := a.Nodes.WithConnection(r.Context(), socket.node, func(ctx context.Context) error {
		if err := a.Store.ValidateFleetAuthority(ctx, socket.authority); err != nil {
			return fmt.Errorf("bind Fleet socket on the current connection: %w", err)
		}
		socket.binding = binding
		return nil
	})
	if !current {
		err = store.ErrFleetDenied
	}
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) fleetIdentities(w http.ResponseWriter, r *http.Request) {
	var asked fleet.SocketRequest
	if !readSSH(w, r, &asked, maxBody) {
		return
	}
	socket, ok := a.fleetSocket(w, r, asked.SocketID)
	if !ok {
		return
	}
	socket.mu.Lock()
	defer socket.mu.Unlock()
	if socket.closed {
		a.fleetFailure(w, r, store.ErrFleetDenied)
		return
	} // Caller validation: closed sockets have no authority.
	response := fleet.IdentitiesResponse{Identities: []fleet.Identity{}}
	current, err := a.Nodes.WithConnection(r.Context(), socket.node, func(ctx context.Context) error {
		if err := a.Store.ValidateFleetAuthority(ctx, socket.authority); err != nil {
			return fmt.Errorf("list Fleet identities on the current connection: %w", err)
		}
		machines, err := a.Store.TopicFleetMachines(ctx, socket.authority.NodeID, socket.authority.TopicID)
		if err != nil {
			return fmt.Errorf("read Fleet signing machines: %w", err)
		}
		inventory, err := a.Store.FleetInventory(ctx)
		if err != nil {
			return fmt.Errorf("read Fleet signing identities: %w", err)
		}
		for _, machine := range machines {
			for _, key := range inventory.Credentials {
				if key.ID == machine.CredentialID {
					response.Identities = append(response.Identities, fleet.Identity{MachineID: machine.ID, Key: key})
				}
			}
		}
		return nil
	})
	if !current {
		err = store.ErrFleetDenied
	}
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, response)
}

func (a *API) fleetIssue(r *http.Request, socket *fleetSocket, asked fleet.SignRequest, requestID string) (*ssh.Signature, *store.FleetRequest, error) {
	socket.mu.Lock()
	defer socket.mu.Unlock()
	// Caller validation: close serializes against issuance on this socket only.
	if socket.closed {
		return nil, nil, store.ErrFleetRequestGone
	}
	var signature *ssh.Signature
	var pending *store.FleetRequest
	current, err := a.Nodes.WithConnection(r.Context(), socket.node, func(ctx context.Context) error {
		var err error
		signature, pending, err = a.Store.FleetSign(ctx, socket.authority, asked.MachineID, requestID, socket.binding, asked.Data, asked.Flags)
		if err != nil {
			return fmt.Errorf("issue Fleet signature on the current connection: %w", err)
		}
		return nil
	})
	if !current {
		err = store.ErrFleetRequestGone
	}
	return signature, pending, err
}

func (a *API) fleetSign(w http.ResponseWriter, r *http.Request) {
	var asked fleet.SignRequest
	if !readSSH(w, r, &asked, sshSignBodyLimit) {
		return
	}
	defer clear(asked.Data)
	socket, ok := a.fleetSocket(w, r, asked.SocketID)
	if !ok {
		return
	}
	a.fleetMu.Lock()
	// Caller validation: register active sign cleanup before shutdown begins waiting.
	if a.fleetStopped {
		a.fleetMu.Unlock()
		a.fleetFailure(w, r, store.ErrFleetRequestGone)
		return
	}
	a.fleetSigns.Add(1)
	a.fleetMu.Unlock()
	defer a.fleetSigns.Done()
	socket.mu.Lock()
	// Caller validation: ordinary agent operations serialize per socket, not globally.
	if socket.closed || socket.busy || len(socket.binding.SessionID) == 0 {
		socket.mu.Unlock()
		a.fleetFailure(w, r, store.ErrFleetDenied)
		return
	}
	socket.busy = true
	socket.mu.Unlock()
	defer func() { socket.mu.Lock(); socket.busy = false; socket.mu.Unlock() }()
	signature, pending, err := a.fleetIssue(r, socket, asked, "")
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	if pending != nil {
		a.fleetMu.Lock()
		if a.fleetPending == nil {
			a.fleetPending = make(map[string]*fleetWait)
		}
		a.fleetPending[pending.ID] = &fleetWait{socket: socket, done: r.Context().Done()}
		a.fleetMu.Unlock()
		defer func(ctx context.Context) {
			a.fleetMu.Lock()
			delete(a.fleetPending, pending.ID)
			a.fleetMu.Unlock()
			// Cleanup is independent of a cancelled HTTP context; never retain an attempt.
			if err := a.Store.CancelFleetRequest(ctx, pending.ID); err != nil {
				a.log().Error("Could not cancel Fleet request", "requestId", pending.ID)
			}
		}(context.WithoutCancel(r.Context()))
		deadline, parseErr := time.Parse(time.RFC3339Nano, pending.Deadline)
		if parseErr != nil {
			a.fleetFailure(w, r, parseErr)
			return
		}
		timer := time.NewTimer(deadline.Sub(a.now()))
		defer timer.Stop()
		// Subscribe before rechecking: buffered notifications cannot lose a decision
		// between creation, registration and the first wait. No locks cross the wait.
		for {
			signature, _, err = a.fleetIssue(r, socket, asked, pending.ID)
			if !errors.Is(err, store.ErrFleetPending) {
				break
			}
			select {
			case <-socket.wake:
			case <-socket.done:
				err = store.ErrFleetRequestGone
			case <-timer.C:
				err = store.ErrFleetRequestGone
			case <-r.Context().Done():
				err = store.ErrFleetRequestGone
			}
			if !errors.Is(err, store.ErrFleetPending) {
				break
			}
		}
	}
	if err != nil {
		a.fleetFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, sshkeys.SignResponse{Format: signature.Format, Blob: signature.Blob})
}

func (a *API) fleetClose(w http.ResponseWriter, r *http.Request) {
	var asked fleet.SocketRequest
	if !readSSH(w, r, &asked, maxBody) {
		return
	}
	socket, ok := a.fleetSocket(w, r, asked.SocketID)
	if !ok {
		return
	}
	a.closeFleetSocket(socket)
	a.fleetMu.Lock()
	delete(a.fleetSockets, asked.SocketID)
	a.fleetMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) closeFleetSocket(socket *fleetSocket) {
	socket.mu.Lock()
	defer socket.mu.Unlock()
	if !socket.closed {
		socket.closed = true
		close(socket.done)
		clear(socket.binding.SessionID)
		clear(socket.binding.HostKey)
	} // Caller validation: cancel only once.
}

func (a *API) stopFleet() {
	a.fleetMu.Lock()
	a.fleetStopped = true
	sockets := make([]*fleetSocket, 0, len(a.fleetSockets))
	for _, socket := range a.fleetSockets {
		sockets = append(sockets, socket)
	}
	clear(a.fleetSockets)
	a.fleetMu.Unlock()
	for _, socket := range sockets {
		a.closeFleetSocket(socket)
	}
	a.fleetSigns.Wait()
}

// CancelFleetConnection must be called by the tunnel-disconnect callback with
// the retiring connection, including same-instance reconnects. It never closes
// sockets on a newer connection. The node must close each local socket as well.
func (a *API) CancelFleetConnection(node nodes.Connected) {
	a.fleetMu.Lock()
	sockets := []*fleetSocket{}
	for id, socket := range a.fleetSockets {
		if socket.node.Record.ID == node.Record.ID && socket.node.InstanceID == node.InstanceID && socket.node.BaseURL == node.BaseURL {
			sockets = append(sockets, socket)
			delete(a.fleetSockets, id)
		}
	}
	a.fleetMu.Unlock()
	for _, socket := range sockets {
		a.closeFleetSocket(socket)
	}
}

// WakeFleetRequests is the event hook for non-HTTP store mutations. HTTP
// mutations call it automatically. Rechecks, never notifications, grant access.
func (a *API) WakeFleetRequests() {
	a.fleetMu.Lock()
	defer a.fleetMu.Unlock()
	for _, wait := range a.fleetPending {
		select {
		case wait.socket.wake <- struct{}{}:
		default:
		}
	}
}

func (a *API) fleetWakeAfter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if r.Method != http.MethodGet {
			a.WakeFleetRequests()
		}
	})
}
