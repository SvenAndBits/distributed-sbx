package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const relayRearmTimeout = 30 * time.Second

// rearmGuestRelay owns only trust files and the pidfile-owned proxy. It never
// stops the VM or any application, including when validation or binding fails.
func (n *Node) rearmGuestRelay(command protocol.LifecycleCommand) {
	custody, held := n.heldOperation(command.TopicID)
	// A superseding command must not inherit this operation's side effects.
	if held == nil || held.OperationID != command.OperationID {
		return
	}
	ctx, cancel := context.WithTimeout(n.lifecycleCtx, relayRearmTimeout)
	defer cancel()
	n.prepMu.Lock()
	prepared := n.prep[command.TopicID]
	ready := prepared != nil && prepared.status == prepReady && prepared.generation == command.Generation
	if ready {
		previousCancel := prepared.cancel
		prepared.cancel = func() { cancel(); previousCancel() }
		defer func() { n.prepMu.Lock(); prepared.cancel = previousCancel; n.prepMu.Unlock() }()
	}
	n.prepMu.Unlock()
	n.announceLifecycle(custody, command.TopicID, held, protocol.LifecycleProgressReport{Status: protocol.OperationRunning, Phase: vm.PhaseRelayTrust})
	status := protocol.RelayProxyStatus{}
	var expiry string
	var shell RootShell
	err := func() error {
		// Do not wake a stopped topic or use another environment generation.
		if !ready {
			return errors.New("relay_proxy_unavailable: sandbox is not ready")
		}
		manager, _, _, _, _, _, _ := n.sandboxManager()
		var available bool
		shell, available = manager.GuestRootShell(command.TopicID, command.Generation)
		if !available {
			return errors.New("relay_proxy_unavailable: guest root shell is not ready")
		}
		if command.Relay == nil || len(command.RelayLeases) == 0 {
			return errors.New("relay_proxy_unavailable: command has no armed declarations")
		}
		config := vm.RelayProxyConfig{TopicID: command.TopicID, Relay: *command.Relay, Leases: command.RelayLeases, TLS: command.RelayTLS}
		if command.Relay.Scheme == "https" {
			if err := vm.ValidateRelayTrust(command.TopicID, command.Relay, command.RelayTLS, time.Now()); err != nil {
				return fmt.Errorf("validate relay re-arm: %w", err)
			}
		} else if command.Relay.Scheme != "http" {
			return errors.New("relay_proxy_unavailable: unknown relay scheme")
		}
		certificate := ""
		if command.RelayTLS != nil {
			certificate = command.RelayTLS.CA
		}
		if err := vm.InstallRelayTrust(ctx, shell, certificate); err != nil {
			return fmt.Errorf("refresh guest relay trust: %w", err)
		}
		var err error
		status, err = vm.ArmGuestRelay(ctx, shell, config)
		if err != nil {
			return fmt.Errorf("re-arm guest relay: %w", err)
		}
		if command.RelayTLS != nil {
			expiry = command.RelayTLS.ExpiresAt
		}
		return nil
	}()
	if err != nil {
		status.Up = false
		// Validation can fail before retiring the old proxy. Report the process
		// still present, rather than treating every arming error as its death.
		if shell != nil {
			observed, inspectErr := vm.GuestRelayStatus(ctx, shell)
			if inspectErr != nil {
				err = errors.Join(err, inspectErr)
			} else {
				status = observed
			}
		}
		status.Error = err.Error()
	}
	n.prepMu.Lock()
	if n.prep[command.TopicID] == prepared && ready {
		prepared.relayProxy = &status
		if err == nil {
			prepared.relayLeafExpiresAt = expiry
			prepared.relay = command.Relay
		} else {
			expiry = prepared.relayLeafExpiresAt
		}
	}
	n.prepMu.Unlock()
	report := protocol.LifecycleProgressReport{Status: protocol.OperationSucceeded, RelayProxy: &status, RelayLeafExpiresAt: expiry}
	if err != nil {
		report.Status = protocol.OperationFailed
		evidence, _ := n.sandboxEvidence(command.TopicID, true)
		if evidence == protocol.LifecycleEvidenceReady {
			report.Retained = protocol.LifecycleReady
		}
		if evidence == protocol.LifecycleEvidenceStopped {
			report.Retained = protocol.LifecycleStopped
		}
		report.Failure = &protocol.LifecycleFailure{Category: protocol.FailureInfrastructure, Code: "relay_proxy_rearm_failed", Message: err.Error(), At: time.Now().UTC(), Generation: command.Generation}
	}
	if err := custody.store.Complete(command.TopicID, LastApplied{
		OperationID: command.OperationID, Generation: command.Generation, Revision: command.Revision,
		Outcome: string(report.Status), Retained: string(report.Retained), RelayProxy: &status, RelayLeafExpiresAt: expiry, AppliedAt: time.Now().UTC(),
	}); err != nil {
		n.log().Warn("could not complete relay re-arm", "topic", command.TopicID, "operation", command.OperationID, "error", err)
		return
	}
	n.announceLifecycle(custody, command.TopicID, held, report)
	n.forgetLifecycleSeq(custody, held.OperationID)
}
