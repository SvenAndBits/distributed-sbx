//go:build linux || darwin

package fleetagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"golang.org/x/sys/unix"
)

const (
	AnnouncementPrefix = "distributed-fleet-agent-v1 "
	brokerHello        = "distributed-fleet-broker-v1"
)

// ConnectGuest runs only over the current VM's leased loopback TCP stream.
func ConnectGuest(ctx context.Context, conn net.Conn) error {
	if err := conn.SetDeadline(time.Now().Add(MetadataTimeout)); err != nil {
		return transportError(err)
	}
	data, err := sshagent.ReadFrame(conn)
	if err != nil {
		return transportError(err)
	}
	if string(data) != brokerHello {
		return errors.New("invalid Fleet guest handshake")
	}
	if err := ctx.Err(); err != nil {
		return transportError(err)
	}
	if err := sshagent.WriteFrame(conn, []byte("ready")); err != nil {
		return transportError(err)
	}
	return transportError(conn.SetDeadline(time.Time{}))
}

// RunGuest hosts only public files and protected Unix listeners. It accepts one
// node broker per lifetime and exits when that stream is retired.
func RunGuest(ctx context.Context, root string, announcement io.Writer) (result error) {
	if err := ProtectDirectory(root); err != nil {
		return err
	}
	fd, err := unix.Open(filepath.Join(root, "agent.lock"), unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return transportError(err)
	}
	lock := os.NewFile(uintptr(fd), "Fleet agent lock")
	defer func() { result = errors.Join(result, lock.Close()) }()
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("fleet guest agent already running: %w", err)
	}
	agents := filepath.Join(root, "agents")
	if err := ProtectDirectory(agents); err != nil {
		return err
	}
	entries, err := os.ReadDir(agents)
	if err != nil {
		return transportError(err)
	}
	for _, entry := range entries {
		file := filepath.Join(agents, entry.Name())
		info, err := os.Lstat(file)
		if err != nil {
			return transportError(err)
		}
		// Disk integrity: singleton lock proves no live predecessor, but only
		// owned socket inodes may be removed, never user files or symlinks.
		if info.Mode()&os.ModeSocket == 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return errors.New("fleet agent directory contains an unexpected file")
		}
		if err := os.Remove(file); err != nil {
			return transportError(err)
		}
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return transportError(err)
	}
	defer func() { result = errors.Join(result, closeConn(listener)) }()
	if err := listener.SetDeadline(time.Now().Add(MetadataTimeout)); err != nil {
		return transportError(err)
	}
	stop := closeOnCancel(ctx, listener)
	defer func() { result = errors.Join(result, stop()) }()
	if _, err := fmt.Fprintf(announcement, "%s%d\n", AnnouncementPrefix, listener.Addr().(*net.TCPAddr).Port); err != nil {
		return transportError(err)
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		return transportError(err)
	}
	defer func() { result = errors.Join(result, closeConn(conn)) }()
	if err := listener.Close(); err != nil {
		return transportError(err)
	}
	if err := conn.SetDeadline(time.Now().Add(MetadataTimeout)); err != nil {
		return transportError(err)
	}
	if err := sshagent.WriteFrame(conn, []byte(brokerHello)); err != nil {
		return transportError(err)
	}
	data, err := sshagent.ReadFrame(conn)
	if err != nil {
		return transportError(err)
	}
	if string(data) != "ready" {
		return errors.New("fleet node did not acknowledge guest helper")
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return transportError(err)
	}
	state := &guestFiles{root: root, agents: agents, listeners: make(map[string]*Listener)}
	ready := make(chan struct{})
	peer := NewPeer(ctx, conn, func(ctx context.Context, packet Packet) (Packet, error) { <-ready; return state.configure(ctx, packet) })
	state.peer = peer
	close(ready)
	defer func() { result = errors.Join(result, state.close(), peer.Close()) }()
	select {
	case <-peer.Done():
	case <-ctx.Done():
	}
	return nil
}

type guestFiles struct {
	mu           sync.Mutex
	root, agents string
	listeners    map[string]*Listener
	peer         *Peer
	targets      []fleet.Target
	config       string
}

func (g *guestFiles) configure(ctx context.Context, packet Packet) (Packet, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if packet.Operation != "configure" {
		return Packet{}, errors.New("unsupported Fleet guest operation")
	}
	// Validate all syntax before touching sockets or publishing discovery paths.
	if _, err := fleet.Files(g.root, g.agents, packet.Targets); err != nil {
		return Packet{}, transportError(err)
	}
	// Public generations are immutable; an unchanged live snapshot reuses its
	// complete generation instead of growing the runtime directory on every list.
	if g.config != "" && fleet.SameSSHConfig(g.targets, packet.Targets) {
		return Packet{Path: g.config}, nil
	}
	// A failed changed-generation publication may already have retired sockets.
	// Do not reuse the previous cache if the inventory changes back afterward.
	g.config = ""
	keep := make(map[string]bool, len(packet.Targets))
	for _, target := range packet.Targets {
		keep[target.ID] = true
		if g.listeners[target.ID] != nil {
			continue
		}
		//nolint:contextcheck // Listener lifetime is the broker's, not this temporary configure request's.
		listener, err := Listen(g.peer.ctx, fleet.TargetAgentPath(g.agents, target.ID), target.ID, RemoteOpen(g.peer), func(error) { slog.Warn("Fleet client transport failed") })
		if err != nil {
			return Packet{}, err
		}
		g.listeners[target.ID] = listener
	}
	for id, listener := range g.listeners {
		if !keep[id] {
			if err := listener.Close(); err != nil {
				return Packet{}, err
			}
			delete(g.listeners, id)
		}
	}
	directory, err := Publish(g.root, g.agents, packet.Targets)
	if err != nil {
		return Packet{}, err
	}
	g.targets = slices.Clone(packet.Targets)
	g.config = filepath.Join(directory, "ssh_config")
	return Packet{Path: g.config}, nil
}

func (g *guestFiles) close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var result error
	for _, listener := range g.listeners {
		result = errors.Join(result, listener.Close())
	}
	return result
}
