package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The node side of a topic's guest sshd (ADR 0060, IDL 0108, IDL 0109): hubd
// asks the node to start sshd and authorise the helper's key, then opens a
// byte stream that the node dials to the guest's loopback sshd through the
// relay seam.

// ErrGuestSSHDMissing is a connect to a topic whose image has no sshd.
var ErrGuestSSHDMissing = vm.ErrGuestSSHDMissing

// ErrGuestSSHDUserLocked is a connect to a topic whose image's login user is
// locked for SSH login.
var ErrGuestSSHDUserLocked = vm.ErrGuestSSHDUserLocked

// GuestSSHDManager is the part of a sandbox manager that runs the guest sshd.
// The production manager implements it; a node whose manager does not answers
// that the sandbox is not ready.
type GuestSSHDManager interface {
	EnsureGuestSSHD(ctx context.Context, topic string, generation uint64, authorizedKey string, env map[string]string, startDir string) (vm.GuestSSHD, error)
}

// readyGuestSSHDTopic is a topic's ready preparation, read the way
// OpenTerminal reads it: a topic being forgotten or without a ready sandbox is
// refused.
func (n *Node) readyGuestSSHDTopic(topicID string) (*sandboxPrep, error) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	n.mu.Lock()
	forgetting := n.forgetting[topicID]
	n.mu.Unlock()
	preparation := n.prep[topicID]
	if forgetting || preparation == nil || preparation.status != prepReady {
		return nil, fmt.Errorf("%w: topic %s", ErrSandboxNotReady, topicID)
	}
	return preparation, nil
}

// EnsureGuestSSHD starts the topic's guest sshd, authorises authorizedKey and
// writes the session environment: the environment a hub terminal of the topic
// gets, built by the same steps (guestLaunchEnv, the topic's Vault and MCP
// credentials, vm.GuestEnv), without TERM and COLORTERM, which the SSH client
// sets. guestEnv is the hub's guest environment, as on OpenTerminal. Sessions
// start in the terminal's directory.
//
// An image without sshd answers ErrGuestSSHDMissing, an image whose login
// user is locked ErrGuestSSHDUserLocked; both raise a topic notice, which a
// later successful ensure clears.
func (n *Node) EnsureGuestSSHD(ctx context.Context, topicID, authorizedKey string, guestEnv map[string]string) (protocol.GuestSSHDAccess, error) {
	preparation, err := n.readyGuestSSHDTopic(topicID)
	if err != nil {
		return protocol.GuestSSHDAccess{}, err
	}
	generation, checkout := preparation.generation, preparation.checkout
	manager, _, _, _, _, _, _ := n.sandboxManager()
	sshd, ok := manager.(GuestSSHDManager)
	// A node without the sandbox build has no guest to run sshd in.
	if !ok {
		return protocol.GuestSSHDAccess{}, fmt.Errorf("%w: this node cannot run a guest sshd", ErrSandboxNotReady)
	}
	// The same composition a terminal runs, which reads node-local state
	// under the node's lifecycle context.
	launch, err := n.guestLaunchEnv(topicID, generation, checkout, guestEnv) //nolint:contextcheck // see above
	if err != nil {
		return protocol.GuestSSHDAccess{}, err
	}
	vaultEpoch, err := n.vaultLaunchEpoch(ctx, topicID)
	if err != nil {
		return protocol.GuestSSHDAccess{}, fmt.Errorf("observe sandbox cloud access: %w", err)
	}
	n.prepMu.Lock()
	// The credentials belong to the preparation that is still current; a
	// lifecycle action that replaced it also replaced the VM.
	if n.prep[topicID] != preparation || preparation.status != prepReady {
		n.prepMu.Unlock()
		return protocol.GuestSSHDAccess{}, fmt.Errorf("%w: topic %s", ErrSandboxNotReady, topicID)
	}
	vaultCredential, err := n.vaultCredentialLocked(preparation, vaultEpoch)
	mcpCredential := preparation.mcpCredential
	// Unlike a terminal, prepMu is released before the credentials reach the
	// guest: the ensure is a guest exec of up to tens of seconds, and holding
	// prepMu would stall every preparation and the idle sweep for that long.
	// The manager's per-topic lock serialises the exec against stop, restart
	// and delete. A lifecycle action that wins in between fails closed: the
	// exec finds no VM, or session.env receives credentials of a replaced
	// preparation, which the node no longer accepts, until the next connect
	// rewrites it.
	n.prepMu.Unlock()
	if err != nil {
		return protocol.GuestSSHDAccess{}, err
	}
	env := vm.GuestEnv(n.guestEndpointURL(), vaultCredential, mcpCredential, "", "", launch)
	access, err := sshd.EnsureGuestSSHD(ctx, topicID, generation, authorizedKey, env, guestWorkDir(checkout))
	switch {
	case errors.Is(err, vm.ErrGuestSSHDMissing):
		n.guestSSHDNotice(topicID, guestSSHDNoticeMissing)
	case errors.Is(err, vm.ErrGuestSSHDUserLocked):
		n.guestSSHDNotice(topicID, guestSSHDNoticeLocked)
	case err == nil:
		n.guestSSHDNotice(topicID, nil)
		return protocol.GuestSSHDAccess{User: access.User, HostKeys: access.HostKeys}, nil
	}
	return protocol.GuestSSHDAccess{}, fmt.Errorf("start guest sshd in topic %s: %w", topicID, err)
}

// guestSSHDNoticeKind is one image defect a connect reports as a topic notice.
type guestSSHDNoticeKind struct{ key, title, detail string }

var (
	guestSSHDNoticeMissing = &guestSSHDNoticeKind{key: "missing", title: "Sandbox image has no sshd", detail: "Install openssh-server in the image."}
	guestSSHDNoticeLocked  = &guestSSHDNoticeKind{
		key: "locked", title: "Sandbox image login user is locked for SSH",
		detail: "Rebuild the image from distributed-sandbox 3.0.0, or run usermod -p '*' on the login user in its Dockerfile.",
	}
)

// guestSSHDNotice raises the topic notice of kind, or clears the standing one
// when kind is nil. It is raised by a failed connect only; nothing probes at
// boot. A notice nobody raised is not cleared, so connects to a working image
// stay out of the operator's notice stream. hubd drops a topic's notices when
// the topic is restarted or recreated.
func (n *Node) guestSSHDNotice(topicID string, kind *guestSSHDNoticeKind) {
	n.prepMu.Lock()
	if n.guestSSHDNotices == nil {
		n.guestSSHDNotices = map[string]string{}
	}
	// Topics that left the prep map — deleted, reset — take their bookkeeping
	// with them, as the minted-secret notices do.
	for known := range n.guestSSHDNotices {
		if _, held := n.prep[known]; !held {
			delete(n.guestSSHDNotices, known)
		}
	}
	standing := n.guestSSHDNotices[topicID]
	if kind == nil {
		delete(n.guestSSHDNotices, topicID)
	} else {
		n.guestSSHDNotices[topicID] = kind.key
	}
	n.prepMu.Unlock()
	if standing != "" && (kind == nil || kind.key != standing) {
		n.Notify(protocol.Notice{TopicID: topicID, Source: "sshd", Key: standing, Cleared: true})
	}
	if kind != nil {
		n.Notify(protocol.Notice{TopicID: topicID, Source: "sshd", Key: kind.key, Title: kind.title, Detail: kind.detail})
	}
}

// DialGuestSSHD connects to the topic's guest sshd on its reserved loopback
// port, through the relay seam that pins the connection to the current VM
// run. The sshd must already run (EnsureGuestSSHD). Stopping, restarting or
// deleting the topic aborts the connection: the manager closes every relay
// target of a VM run it stops. An open connection keeps the topic from idle
// stop until it is closed.
func (n *Node) DialGuestSSHD(ctx context.Context, topicID string) (net.Conn, error) {
	preparation, err := n.readyGuestSSHDTopic(topicID)
	if err != nil {
		return nil, err
	}
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return nil, fmt.Errorf("%w: topic %s", ErrSandboxNotReady, topicID)
	}
	guest, ok := manager.GuestRelay(topicID, preparation.generation)
	if !ok {
		return nil, fmt.Errorf("%w: topic %s", ErrSandboxNotReady, topicID)
	}
	address, err := guest.Confirm(ctx, vm.GuestSSHDPort)
	if err == nil {
		var conn net.Conn
		conn, err = guest.DialContext(ctx, "tcp", address)
		if err == nil {
			return n.publishGuestSSHDStream(topicID, preparation, conn, guest)
		}
	}
	err = guestRelayError(err)
	// A listener that is not there is an sshd nobody started, not a missing
	// resource of the caller's.
	if errors.Is(err, ErrNotFound) {
		err = fmt.Errorf("%w: the guest sshd is not listening; start it first: %v", ErrSandboxNotReady, err) //nolint:errorlint // the cause is not a missing resource of the caller's
	}
	return nil, errors.Join(err, guest.Close())
}

// publishGuestSSHDStream records an open stream for idle stop, under the same
// locks and readiness check that publish a terminal.
func (n *Node) publishGuestSSHDStream(topicID string, preparation *sandboxPrep, conn net.Conn, guest vm.RelayTarget) (net.Conn, error) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.prep[topicID] != preparation || preparation.status != prepReady || n.forgetting[topicID] {
		return nil, errors.Join(fmt.Errorf("%w: topic %s", ErrSandboxNotReady, topicID), conn.Close(), guest.Close())
	}
	if n.guestSSHDStreams == nil {
		n.guestSSHDStreams = map[string]int{}
	}
	n.guestSSHDStreams[topicID]++
	return &guestSSHDStream{Conn: conn, node: n, topic: topicID, guest: guest}, nil
}

// guestSSHDStream is one open connection to a guest sshd. Closing it releases
// the relay target and ends the topic's activity it counted for.
type guestSSHDStream struct {
	net.Conn
	node   *Node
	topic  string
	guest  vm.RelayTarget
	once   sync.Once
	closed error
}

func (s *guestSSHDStream) Close() error {
	s.once.Do(func() {
		s.closed = errors.Join(s.Conn.Close(), s.guest.Close())
		s.node.mu.Lock()
		s.node.guestSSHDStreams[s.topic]--
		if s.node.guestSSHDStreams[s.topic] == 0 {
			delete(s.node.guestSSHDStreams, s.topic)
		}
		s.node.mu.Unlock()
	})
	return s.closed
}

// openGuestSSHDStreamsLocked is how many sshd streams of a topic are open. The
// caller holds mu.
func (n *Node) openGuestSSHDStreamsLocked(topicID string) int {
	return n.guestSSHDStreams[topicID]
}
