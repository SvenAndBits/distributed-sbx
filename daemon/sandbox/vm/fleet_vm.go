//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/fleetagent"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

type fleetBridge struct {
	SSHAgentBridge
	peer      *fleetagent.Peer
	broker    *fleetagent.Broker
	peerClose sync.Once
}

func (b *fleetBridge) Configure(ctx context.Context, targets []fleet.Target) (string, error) {
	packet, err := b.peer.Call(ctx, fleetagent.Packet{Operation: "configure", Targets: targets})
	if err != nil {
		return "", fmt.Errorf("configure Fleet guest helper: %w", err)
	}
	return packet.Path, nil
}

func (b *fleetBridge) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), fleetagent.MetadataTimeout)
	defer cancel()
	// Broker retirements are host-side SSH sessions: one that failed to close
	// may still be open, so every Close reports it again.
	brokerErr := b.broker.Close(ctx)
	// The peer keeps its stream's failure, which a later Close would repeat
	// although the stream is closed. Its outcome is reported by the first
	// Close; the shared SSH bridge reports what remains unconfirmed.
	var peerErr error
	b.peerClose.Do(func() { peerErr = b.peer.Close() })
	return errors.Join(brokerErr, peerErr, b.SSHAgentBridge.Close())
}

// StartFleetAgent reuses SSH's runtime lease and verified helper-exit cleanup,
// without using its serialized request handler or Git configuration.
func (m *Manager) StartFleetAgent(ctx context.Context, topic string, generation uint64, user SSHUser, validate func(context.Context) error, apply func(context.Context, string) error, open fleetagent.Open) (FleetAgentBridge, error) {
	if err := m.provisionFleet(ctx, topic, generation, user); err != nil {
		return nil, err
	}
	b := &fleetBridge{broker: &fleetagent.Broker{Open: open}}
	bridge, err := m.StartSSHAgent(ctx, topic, generation, SSHAgentConfig{
		User: user.UID, RuntimeDir: FleetRuntimeDir, Binary: LayerFleetAgent, Announcement: fleetagent.AnnouncementPrefix,
		Validate: validate, Apply: apply,
		Connect: func(ctx context.Context, conn net.Conn) error {
			if err := fleetagent.ConnectGuest(ctx, conn); err != nil {
				return fmt.Errorf("connect Fleet guest helper: %w", err)
			}
			b.peer = fleetagent.NewPeer(context.WithoutCancel(ctx), conn, b.broker.Handle)
			return nil
		},
		Serve: func(ctx context.Context, _ net.Conn) error {
			select {
			case <-ctx.Done():
			case <-b.peer.Done():
			}
			closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), fleetagent.MetadataTimeout)
			defer cancel()
			return errors.Join(b.broker.Close(closing), b.peer.Close())
		},
	})
	if err != nil {
		return nil, err
	}
	b.SSHAgentBridge = bridge
	return b, nil
}

func (m *Manager) provisionFleet(ctx context.Context, topic string, generation uint64, user SSHUser) error {
	// Caller validation: UID/GID become arguments in a root provisioning command.
	for _, id := range []string{user.UID, user.GID} {
		if _, err := strconv.ParseUint(id, 10, 32); err != nil {
			return errors.New("fleet image user UID and GID must be numeric")
		}
	}
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return err
	}
	defer release()
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return err
	}
	check, err := sb.Shell(ctx, `ssh -V 2>&1`)
	if err != nil {
		return fmt.Errorf("probe Fleet guest OpenSSH: %w", err)
	}
	// Environment version handling: ordinary clients must support host-bound SSH.
	if check.ExitCode() != 0 || !fleet.ClientSupported(strings.TrimSpace(check.Stdout())) {
		return errors.New("fleet requires OpenSSH >=8.9; update the sandbox image")
	}
	command := fmt.Sprintf("test ! -L %s && mkdir -p %s && chown %s:%s %s && chmod 700 %s", FleetRuntimeDir, FleetRuntimeDir, user.UID, user.GID, FleetRuntimeDir, FleetRuntimeDir)
	result, err := sb.Shell(ctx, command, microsandbox.WithExecUser("0"))
	if err != nil {
		return fmt.Errorf("protect Fleet guest runtime: %w", err)
	}
	if result.ExitCode() != 0 {
		return errors.New("cannot protect Fleet runtime directory")
	}
	return nil
}
