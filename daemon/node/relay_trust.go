package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func (n *Node) installGuestRelayTrust(ctx context.Context, topicID string, preparation *sandboxPrep, cfg *sandbox.Config, report vm.ProgressFunc) error {
	if preparation.relay == nil || len(cfg.Relay.Leases) == 0 {
		return nil
	}
	report(vm.Progress{Phase: vm.PhaseRelayTrust})
	certificate, expiry := "", ""
	if preparation.relay.Scheme == "https" {
		if err := vm.ValidateRelayTrust(topicID, preparation.relay, preparation.relayTLS, time.Now()); err != nil {
			return fmt.Errorf("validate guest relay trust: %w", err)
		}
		certificate, expiry = preparation.relayTLS.CA, preparation.relayTLS.ExpiresAt
	} else if preparation.relay.Scheme != "http" {
		return errors.New("relay_guest_trust_invalid: unknown relay scheme")
	}
	manager, _, _, _, _, _, _ := n.sandboxManager()
	shell, ready := manager.GuestRootShell(topicID, preparation.generation)
	if !ready {
		return errors.New("relay_guest_trust_unavailable: guest root shell is not ready")
	}
	if err := vm.InstallRelayTrust(ctx, shell, certificate); err != nil {
		return fmt.Errorf("install guest relay trust: %w", err)
	}
	proxyConfig := vm.RelayProxyConfig{TopicID: topicID, Relay: *preparation.relay, TLS: preparation.relayTLS}
	for _, lease := range cfg.Relay.Leases {
		proxyConfig.Leases = append(proxyConfig.Leases, protocol.RelayLeaseBoot{Key: lease.Key, Subdomain: lease.Subdomain, Port: lease.Port, Address: lease.Address})
	}
	status, armErr := vm.ArmGuestRelay(ctx, shell, proxyConfig)
	if armErr != nil {
		status.Error = armErr.Error()
	}
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	// An obsolete preparation cannot publish evidence for its replacement.
	if n.prep[topicID] != preparation {
		return errors.New("relay_guest_trust_stale: preparation was superseded")
	}
	preparation.relayProxy = &status
	if armErr != nil {
		preparation.relayTLS = nil
		return fmt.Errorf("arm declared relay: %w", armErr)
	}
	preparation.relayLeafExpiresAt = expiry
	preparation.relayTLS = nil
	return nil
}
