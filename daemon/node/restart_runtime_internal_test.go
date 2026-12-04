package node

import (
	"context"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRestartEarlyFailureRestoresRuntimeMetadataAndKeepsAttemptSequencing(t *testing.T) {
	n := internalNode(t)
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	prior := &sandboxPrep{
		status: prepReady, generation: 1, effective: &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "applied"},
		checkout: "applied-checkout", declaredImage: "applied-image", digest: "applied-digest", baseVersion: "applied-version",
		relay: &protocol.RelayAuthority{}, relayLeafExpiresAt: "applied-expiry",
		vaultCredential: "applied-bearer", vaultOperationID: "successful-boot", vaultIncarnation: "applied-incarnation",
		vaultAccessEpoch: 2, hubGeneration: 3, hubAllow: []string{"applied.example"},
		cancel: cancel, done: make(chan struct{}),
	}
	p := &sandboxPrep{
		status: prepPreparing, generation: 1, effective: &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "candidate"},
		resetPrior: prior, cancel: cancel, done: make(chan struct{}), phase: protocol.PhaseUpdatingCheckout, output: "failed fetch output",
	}
	n.prep["topic"] = p
	done := p.done
	n.failReset(t.Context(), "topic", p, &scriptedGuest{}, "fetch failed")
	if n.prep["topic"] != p || p.done != done || p.done == prior.done {
		t.Fatal("rollback replaced the attempt's sequencing; deferred cleanup could race the next reset")
	}
	if p.effective != prior.effective || p.vaultCredential != prior.vaultCredential || p.vaultOperationID != prior.vaultOperationID || p.vaultIncarnation != prior.vaultIncarnation || p.vaultAccessEpoch != prior.vaultAccessEpoch {
		t.Fatal("surviving runtime lost its configuration or VM-scoped vault authority")
	}
	if p.relay != prior.relay || p.relayLeafExpiresAt != prior.relayLeafExpiresAt || p.digest != prior.digest || p.declaredImage != prior.declaredImage || p.baseVersion != prior.baseVersion || p.checkout != prior.checkout || p.hubGeneration != prior.hubGeneration {
		t.Fatal("surviving runtime lost applied relay, image, network or checkout metadata")
	}
	if p.status != prepReady || p.failure != "fetch failed" || p.phase != protocol.PhaseUpdatingCheckout || p.output != "failed fetch output" {
		t.Fatal("rollback erased failure evidence")
	}
}

func TestRestartRollbackRequiresPreparationAndCustodyFences(t *testing.T) {
	for _, stale := range []string{"preparation", "custody"} {
		t.Run(stale, func(t *testing.T) {
			n := internalNode(t)
			store := &AcceptanceStore{Dir: t.TempDir()}
			n.UseLifecycleCustody(store, nil)
			operationID := "reset"
			if stale == "custody" {
				operationID = "newer-reset"
			}
			if err := store.Accept("topic", Acceptance{OperationID: operationID, Kind: string(protocol.OperationRestart), Generation: 1, Daemon: n.InstanceID()}); err != nil {
				t.Fatal(err)
			}
			if err := store.Run("topic", operationID); err != nil {
				t.Fatal(err)
			}
			_, cancel := context.WithCancel(t.Context())
			defer cancel()
			candidate := &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "candidate"}
			p := &sandboxPrep{
				status: prepPreparing, generation: 1, effective: candidate, vaultOperationID: "reset", cancel: cancel,
				resetPrior: &sandboxPrep{status: prepReady, generation: 1, effective: &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "applied"}},
			}
			n.prep["topic"] = p
			if stale == "preparation" {
				n.prep["topic"] = &sandboxPrep{status: prepPreparing, generation: 1, effective: candidate, cancel: cancel}
			}
			current := n.prep["topic"]
			n.failReset(t.Context(), "topic", p, &scriptedGuest{}, "late failure")
			if n.prep["topic"] != current || current.effective != candidate || current.status != prepPreparing || current.failure != "" {
				t.Fatal("stale failure restored an earlier runtime or changed current preparation")
			}
			record, found, err := store.Read("topic")
			if err != nil || !found || record.Current == nil || record.Current.OperationID != operationID || record.LastApplied != nil {
				t.Fatalf("stale failure completed current custody: %+v, %v", record, err)
			}
		})
	}
}

func TestRestartRollbackRejectsUnprovenPriorRuntime(t *testing.T) {
	for _, priorState := range []string{"different generation", "unfinished preparation", "failed preparation"} {
		t.Run(priorState, func(t *testing.T) {
			n := internalNode(t)
			_, cancel := context.WithCancel(t.Context())
			defer cancel()
			prior := &sandboxPrep{status: prepReady, generation: 1, effective: &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "prior"}}
			candidate := &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "candidate"}
			p := &sandboxPrep{status: prepPreparing, generation: 1, effective: candidate, resetPrior: prior, cancel: cancel}
			switch priorState {
			case "different generation":
				prior.generation = 0
			case "unfinished preparation":
				prior.status = prepPreparing
			case "failed preparation":
				prior.status = prepFailed
			}
			n.prep["topic"] = p
			n.failReset(t.Context(), "topic", p, &scriptedGuest{}, "restart failed")
			if p.effective != candidate {
				t.Fatal("restart restored a stamp that cannot describe the retained runtime")
			}
			if p.failure != "restart failed" {
				t.Fatal("restart failure was not recorded")
			}
		})
	}
}
