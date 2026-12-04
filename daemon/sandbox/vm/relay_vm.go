//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type guestRelay struct {
	manager     *Manager
	identity    string
	sandbox     attachedSandbox
	bootID      string // guarded by the manager's per-topic lifecycle lock
	done        chan struct{}
	mu          sync.Mutex
	connections map[*tcpConn]struct{}
}

func (m *Manager) GuestRelay(topic string, generation uint64) (RelayTarget, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	identity := protocol.TopicResourceIdentity(topic, generation)
	sb := m.attached[identity]
	if sb == nil {
		return nil, false
	}
	g := &guestRelay{manager: m, identity: identity, sandbox: sb, done: make(chan struct{}), connections: make(map[*tcpConn]struct{})}
	if m.relayTargets == nil {
		m.relayTargets = make(map[*guestRelay]struct{})
	}
	m.relayTargets[g] = struct{}{}
	return g, true
}

// Close releases this request's target and resets its connections. Each reset
// is bounded by the runtime, so teardown does not wait on a peer.
func (g *guestRelay) Close() error {
	g.manager.mu.Lock()
	delete(g.manager.relayTargets, g)
	g.manager.mu.Unlock()
	g.mu.Lock()
	select {
	case <-g.done:
		g.mu.Unlock()
		return nil
	default:
	}
	close(g.done)
	connections := g.connections
	g.connections = make(map[*tcpConn]struct{})
	g.mu.Unlock()
	var errs []error
	for c := range connections {
		if err := c.Abort(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) closeRelayTargets(ctx context.Context, identity string) {
	m.mu.Lock()
	var targets []*guestRelay
	for g := range m.relayTargets {
		if identity == "" || g.identity == identity {
			targets = append(targets, g)
		}
	}
	m.mu.Unlock()
	for _, g := range targets {
		if err := g.Close(); err != nil {
			// Remote relay cleanup is an operator diagnostic, not evidence that
			// the VM lifecycle failed. Returning it would corrupt node state after
			// a successful archive/reset/delete. Keep the exact resource and cause.
			logger := m.log
			// Standalone managers report to the process logger, as deny readers do.
			if logger == nil {
				logger = slog.Default()
			}
			topic, generation, _ := protocol.ParseTopicResourceIdentity(g.identity)
			outcome := "acknowledged"
			var unknown *RemoteCleanupUnknown
			if errors.As(err, &unknown) {
				outcome = "unknown"
			}
			logger.WarnContext(ctx, "guest relay cleanup failed; continuing VM lifecycle",
				"topic", topic, "generation", generation, "sandbox", g.sandbox.Name(), "remote_cleanup", outcome, "error", err)
		}
	}
}

func (g *guestRelay) confirm(ctx context.Context, port int) (string, error) {
	select {
	case <-g.done:
		return "", net.ErrClosed
	default:
	}
	g.manager.mu.Lock()
	current := g.manager.attached[g.identity]
	g.manager.mu.Unlock()
	// Defend this request against a reset reusing the topic/generation name.
	// All name-resolving SDK calls below are inside the manager's lifecycle lock.
	if current != g.sandbox {
		return "", errors.New("relay VM run was replaced")
	}
	vm, err := sdkSandbox(g.sandbox)
	if err != nil {
		return "", err
	}
	boot, err := vm.FS().ReadString(ctx, "/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("reading guest boot identity: %w", err)
	}
	// SDK filesystem calls resolve by name. Also fence an externally restarted
	// runtime whose replacement the manager has not reconciled yet.
	if boot == "" || (g.bootID != "" && boot != g.bootID) {
		return "", errors.New("relay guest boot identity changed")
	}
	g.bootID = boot
	var tables [4]string
	for i, file := range []string{"/proc/1/net/tcp", "/proc/1/net/tcp6", "/proc/1/net/fib_trie", "/proc/1/net/if_inet6"} {
		data, err := vm.FS().Read(ctx, file)
		if err != nil {
			return "", fmt.Errorf("reading guest init's %s: %w", file, err)
		}
		tables[i] = string(data)
	}
	return guestRelayAddress(tables[0], tables[1], tables[2], tables[3], port)
}

func (g *guestRelay) Confirm(ctx context.Context, port int) (string, error) {
	release, err := g.manager.locks.acquire(ctx, g.identity)
	if err != nil {
		return "", err
	}
	defer release()
	return g.confirm(ctx, port)
}

func (g *guestRelay) DialContext(ctx context.Context, _, address string) (net.Conn, error) {
	release, err := g.manager.locks.acquire(ctx, g.identity)
	if err != nil {
		return nil, err
	}
	defer release()
	_, service, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("relay address: %w", err)
	}
	port, err := strconv.Atoi(service)
	if err != nil {
		return nil, fmt.Errorf("relay port: %w", err)
	}
	before, err := g.confirm(ctx, port)
	if err != nil {
		return nil, err
	}
	if before != address {
		return nil, errors.New("guest relay listener changed address")
	}
	c, err := dialGuestTCP(ctx, g.sandbox, address)
	if err != nil {
		return nil, err
	}
	after, err := g.confirm(ctx, port)
	if err != nil || after != before {
		return nil, errors.Join(err, errors.New("guest relay listener changed after connect"), c.Abort())
	}
	g.mu.Lock()
	select {
	case <-g.done:
		g.mu.Unlock()
		return nil, errors.Join(net.ErrClosed, c.Abort())
	default:
	}
	c.onClose = func() { g.mu.Lock(); delete(g.connections, c); g.mu.Unlock() }
	c.relayDone = g.done
	g.connections[c] = struct{}{}
	g.mu.Unlock()
	return c, nil
}
