package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// sandboxBootReceipt binds runtime readiness to a stamped declaration, not just
// the disk's prepared mark. Restart keeps that disk while replacing its runtime.
// Pending receipts are written before replacement; only finishPreparation can
// record a proven runtime. Neither receipt is configuration history.
type sandboxBootReceipt struct {
	OperationID string `json:"operationId"`
	RuntimeHash string `json:"runtimeHash"`
	Proven      bool   `json:"proven"`
}

func bootReceiptPath(prepared *sandbox.PreparedStore, identity string) (string, error) {
	// Caller validation: use the prepared store's identity validation before
	// using the same identity in this adjacent node-owned filesystem namespace.
	if _, err := prepared.Fenced(identity); err != nil {
		return "", fmt.Errorf("validate sandbox boot receipt identity: %w", err)
	}
	return filepath.Join(prepared.Dir, identity+".boot"), nil
}

func readBootReceipt(prepared *sandbox.PreparedStore, identity string) (*sandboxBootReceipt, error) {
	if prepared == nil { // Direct manager harnesses without a mark store keep no boot receipts.
		return nil, nil
	}
	path, err := bootReceiptPath(prepared, identity)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// Installed VMs prepared before boot receipts have no declaration
		// binding. Keep their existing recovery until an explicit boot writes
		// one; every new replacement writes its receipt before touching a VM.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sandbox boot receipt: %w", err)
	}
	var receipt sandboxBootReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return nil, fmt.Errorf("decode sandbox boot receipt: %w", err)
	}
	// Disk integrity: an empty declaration hash cannot identify a recovered boot.
	if receipt.RuntimeHash == "" {
		return nil, errors.New("sandbox boot receipt requires a runtime hash")
	}
	return &receipt, nil
}

func writeBootReceipt(prepared *sandbox.PreparedStore, identity string, receipt *sandboxBootReceipt) error {
	path, err := bootReceiptPath(prepared, identity)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("encode sandbox boot receipt: %w", err)
	}
	if err := os.WriteFile(path+".tmp", raw, 0o600); err != nil {
		return fmt.Errorf("write sandbox boot receipt: %w", err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return fmt.Errorf("publish sandbox boot receipt: %w", err)
	}
	return nil
}

func clearBootReceipt(prepared *sandbox.PreparedStore, identity string) error {
	path, err := bootReceiptPath(prepared, identity)
	if err != nil {
		return err
	}
	for _, held := range []string{path, path + ".tmp"} {
		if err := os.Remove(held); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove sandbox boot receipt: %w", err)
		}
	}
	return nil
}

func (n *Node) beginSandboxBoot(ctx context.Context, topic string, p *sandboxPrep) bool {
	prepared := n.preparedMarks()
	if prepared == nil { // Direct manager harnesses have no persistent recovery state.
		return true
	}
	n.prepMu.Lock()
	_, held := n.heldOperation(topic)
	// Preparation identity, cancellation and custody fence stale work from
	// replacing the durable receipt of another operation's runtime.
	current := n.prep[topic] == p && ctx.Err() == nil &&
		(n.lifecycle == nil || (p.vaultOperationID == "" && held == nil) ||
			(held != nil && held.OperationID == p.vaultOperationID && held.Generation == p.generation))
	if !current {
		n.prepMu.Unlock()
		return false
	}
	identity := protocol.TopicResourceIdentity(topic, p.generation)
	err := func() error {
		// Caller validation: every recoverable boot must identify its declaration.
		if p.effective == nil || p.effective.RuntimeConfigHash == "" {
			return errors.New("sandbox boot requires a stamped runtime hash")
		}
		if err := prepared.Fence(identity); err != nil {
			return fmt.Errorf("record sandbox replacement fence: %w", err)
		}
		receipt := &sandboxBootReceipt{OperationID: p.vaultOperationID, RuntimeHash: p.effective.RuntimeConfigHash}
		if err := writeBootReceipt(prepared, identity, receipt); err != nil {
			return err
		}
		p.bootReceipt = receipt
		return nil
	}()
	n.prepMu.Unlock()
	if err != nil {
		n.failPrep(topic, p, err.Error())
		return false
	}
	return true
}

func (n *Node) unprovenLegacyBoot(topic string, generation uint64) (bool, error) {
	if n.lifecycle == nil { // Legacy topics without lifecycle custody have no newer boot attempt to inspect.
		return false, nil
	}
	record, found, err := n.lifecycle.store.Read(topic)
	if err != nil {
		return false, fmt.Errorf("read sandbox boot custody: %w", err)
	}
	if !found {
		return false, nil
	}
	// Installed disks created before receipts must not inherit an earlier mark
	// after a failed or interrupted boot. Accepted-only work has not executed;
	// successful relay maintenance retains its explicit prior boot identity.
	if held := record.Current; held != nil && held.Generation == generation && held.Status == AcceptanceRunning {
		switch protocol.OperationKind(held.Kind) {
		case protocol.OperationPrepare, protocol.OperationRestart, protocol.OperationRecreate:
			return true, nil
		}
	}
	if applied := record.LastApplied; applied != nil && applied.Generation == generation && applied.Outcome == string(protocol.OperationFailed) {
		_, err := appliedBootOperation(applied, generation)
		return err != nil, nil
	}
	return false, nil
}
