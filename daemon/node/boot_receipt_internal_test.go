package node

import (
	"context"
	"os"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestStaleSandboxBootCannotReplaceCurrentRuntimeReceipt(t *testing.T) {
	for _, stale := range []string{"preparation", "custody", "cancelled"} {
		t.Run(stale, func(t *testing.T) {
			n := internalNode(t)
			marks := &sandbox.PreparedStore{Dir: t.TempDir()}
			n.UseSandboxPreparations(marks)
			identity := protocol.TopicResourceIdentity("topic", 1)
			if _, err := marks.Mark(identity, 0, []string{}, []string{}); err != nil {
				t.Fatal(err)
			}
			if err := writeBootReceipt(marks, identity, &sandboxBootReceipt{RuntimeHash: "applied", Proven: true}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := &sandboxPrep{generation: 1, effective: &protocol.EffectiveSandboxConfig{RuntimeConfigHash: "stale"}, cancel: cancel}
			n.prep["topic"] = p
			switch stale {
			case "preparation":
				n.prep["topic"] = &sandboxPrep{generation: 1, cancel: cancel}
			case "cancelled":
				cancel()
			case "custody":
				store := &AcceptanceStore{Dir: t.TempDir()}
				n.UseLifecycleCustody(store, nil)
				if err := store.Accept("topic", Acceptance{OperationID: "newer", Kind: string(protocol.OperationRestart), Generation: 1, Daemon: n.InstanceID()}); err != nil {
					t.Fatal(err)
				}
				p.vaultOperationID = "older"
			}
			if n.beginSandboxBoot(ctx, "topic", p) {
				t.Fatal("stale work was admitted to runtime replacement")
			}
			receipt, err := readBootReceipt(marks, identity)
			if err != nil || receipt == nil || receipt.RuntimeHash != "applied" || !receipt.Proven {
				t.Fatalf("current receipt changed: %+v, %v", receipt, err)
			}
			if fenced, err := marks.Fenced(identity); err != nil || fenced {
				t.Fatalf("stale work fenced the current runtime: %v, %v", fenced, err)
			}
		})
	}
}

func TestSandboxBootReceiptCleanupRemovesPendingEvidence(t *testing.T) {
	n := internalNode(t)
	marks := &sandbox.PreparedStore{Dir: t.TempDir()}
	n.UseSandboxPreparations(marks)
	identity := protocol.TopicResourceIdentity("topic", 1)
	if err := marks.Fence(identity); err != nil {
		t.Fatal(err)
	}
	if err := writeBootReceipt(marks, identity, &sandboxBootReceipt{RuntimeHash: "pending"}); err != nil {
		t.Fatal(err)
	}
	if err := marks.Unfence(identity); err != nil {
		t.Fatal(err)
	}
	discovery := n.cleanupPrepared("topic", 1, nil)
	if len(discovery.Leftovers) != 1 || discovery.Leftovers[0] != identity {
		t.Fatalf("receipt-only prepared state was omitted from cleanup discovery: %+v", discovery)
	}
	ack := n.cleanupPrepared("topic", 1, []string{identity})
	if ack.Outcome != protocol.CleanupRemoved {
		t.Fatalf("cleanup = %+v", ack)
	}
	if receipt, err := readBootReceipt(marks, identity); err != nil || receipt != nil {
		t.Fatalf("pending receipt survived cleanup: %+v, %v", receipt, err)
	}
	if held, err := marks.Held(identity); err != nil || held {
		t.Fatalf("prepared fence survived cleanup: %v, %v", held, err)
	}
}

func TestCorruptSandboxBootReceiptFailsClosed(t *testing.T) {
	marks := &sandbox.PreparedStore{Dir: t.TempDir()}
	identity := protocol.TopicResourceIdentity("topic", 1)
	if _, err := marks.Mark(identity, 0, []string{}, []string{}); err != nil {
		t.Fatal(err)
	}
	path, err := bootReceiptPath(marks, identity)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"proven":true}`, `{"runtimeHash":`, `{} {}`} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readBootReceipt(marks, identity); err == nil {
			t.Fatalf("corrupt receipt accepted: %s", raw)
		}
	}
}
