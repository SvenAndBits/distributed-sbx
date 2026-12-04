package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// CleanupTopic fences a deleted generation, joins its active work, and removes
// only the exact identities in the Hub's durable manifest. Every category is
// attempted and represented in the acknowledgement; retries are idempotent.
func (n *Node) CleanupTopic(ctx context.Context, command protocol.CleanupCommand) (protocol.CleanupAck, error) {
	if command.TopicID == "" || command.OperationID == "" {
		return protocol.CleanupAck{}, fmt.Errorf("%w: cleanup names its topic and operation", ErrInvalid)
	}
	custody := n.lifecycle
	if custody == nil {
		return protocol.CleanupAck{}, errors.New("this node holds no lifecycle custody store")
	}
	// Cancel before contending, the way ForgetTopic and startTopicReset do. The
	// topic's operation lock is held for the whole of a preparation — the image
	// build included, which is bounded in twenty minutes and not in seconds —
	// so a deletion that only waited for it would sit through the build of an
	// environment nobody is going to use. Cancelling first turns that wait into
	// a wait for the preparation to notice its context is done.
	//
	// A whole statement rather than a nested lock: prepMu is released before
	// the operation lock is taken, because everything else takes them the other
	// way round (HardResetTopic, then startTopicReset inside it).
	//
	// The generation is what keeps a stale command harmless. FenceCleanup below
	// refuses one for a generation this node has moved past — and refuses it
	// before removing anything — so a cancel that ran ahead of that fence
	// without a generation of its own would kill the live preparation and then
	// clean nothing, leaving the topic with neither.
	n.cancelPreparation(command.TopicID, command.Generation)

	topicOperation := n.topicOperation(command.TopicID)
	topicOperation.Lock()
	defer topicOperation.Unlock()

	custody.mu.Lock()
	err := custody.store.FenceCleanup(command.TopicID, DeletionFence{
		OperationID: command.OperationID, Generation: command.Generation, AcceptedAt: time.Now().UTC(),
	})
	custody.mu.Unlock()
	if err != nil {
		return protocol.CleanupAck{}, fmt.Errorf("fence cleanup %s: %w", command.OperationID, err)
	}
	n.endTopicCheckoutReads(command.TopicID)
	ack, err := n.cleanupExactResources(
		ctx, command.TopicID, command.OperationID, command.Generation, command.Generation, command.Resources,
	)
	if err != nil {
		return ack, err
	}
	// The topic is leaving this machine — this errand is the hub's deletion,
	// not the recreate's old-generation cleanup, which calls
	// cleanupExactResources directly and keeps the images it is about to
	// build again. Its claim on the project images it built goes with it, and
	// an image no other topic wants leaves the runtime's cache. Only once the
	// VM is confirmed gone: an image is the disk a running VM booted from,
	// and a failed VM removal is retried.
	if ack.VMs.Outcome == protocol.CleanupRemoved || ack.VMs.Outcome == protocol.CleanupAbsent {
		manager, _, _, _, _, _, _ := n.sandboxManager()
		n.releaseBuiltImages(ctx, command.TopicID, manager)
	}
	// Deletion custody: the cleanup completes only after all captured
	// processes and sandbox resources are confirmed gone.
	if completeCleanup(ack) == nil {
		ack.CompletedAt = time.Now().UTC()
	}
	return ack, nil
}

func (n *Node) cleanupExactResources(
	ctx context.Context, topicID, operationID string, proofGeneration, resourceFence uint64,
	resources protocol.TopicResources,
) (protocol.CleanupAck, error) {
	terms, preparationDone := n.claimCleanupTerminals(topicID)
	terminals := cleanupOutcome(false)
	for _, term := range terms {
		// Cleanup cannot claim completion while descendants survive a caller
		// cancellation, so process-tree termination deliberately has no context.
		if err := n.cleanupEnd(term.live); err != nil { //nolint:contextcheck
			terminals = cleanupFailure("process_end_failed", err.Error(), append(terminals.Leftovers, term.ID))
			continue
		}
		n.finishCleanupTerminal(term)
	}
	if preparationDone != nil {
		select {
		case <-preparationDone:
		case <-ctx.Done():
			return protocol.CleanupAck{}, fmt.Errorf("join lifecycle preparation: %w", ctx.Err())
		}
	}

	ack := protocol.CleanupAck{
		TopicID: topicID, OperationID: operationID, Generation: proofGeneration,
		Terminals: terminals,
	}
	ack.Signing = n.cleanupSigning(ctx, topicID, resourceFence, resources.Signing)
	ack.VMs, ack.Snapshots = n.cleanupVMResources(ctx, topicID, resourceFence, resources)
	if ack.Signing.Code == "ssh_cleanup_unknown" && (ack.VMs.Outcome == protocol.CleanupRemoved || ack.VMs.Outcome == protocol.CleanupAbsent) && n.sshVMsRemoved(resources) {
		ack.Signing = protocol.CleanupResult{Outcome: protocol.CleanupRemoved}
	}
	ack.Prepared = n.cleanupPrepared(topicID, resourceFence, resources.Prepared)
	ack.Output = n.cleanupOutput(topicID, resourceFence, resources.Output)
	// Credential custody cannot be retired while VM shutdown is unconfirmed.
	if ack.VMs.Outcome == protocol.CleanupFailed || ack.Snapshots.Outcome == protocol.CleanupFailed {
		ack.Sentinels = cleanupFailure("vm_cleanup_failed", "OAuth custody retained because sandbox deletion failed", slices.Clone(resources.Sentinels))
	} else {
		ack.Sentinels = n.cleanupOAuthAfterShutdown(ctx, topicID, resourceFence, resources.Sentinels)
	}
	ack.Minted = n.cleanupMinted(topicID, resourceFence, resources.Minted)
	ack.DockerWorking, ack.DockerVolumes = n.cleanupManagedStorage(ctx, topicID, resourceFence, resources, ack.VMs)
	ack.CompletedAt = time.Now().UTC()

	return ack, nil
}

// cancelPreparation tells a topic's in-flight preparation to stop, if it has
// one for generation or older, and returns without waiting for it. Nothing is
// removed: the entry is the preparation's own to finish with, and whoever takes
// the topic's operation lock next is who waits.
//
// Two conditions, each defending something the caller is about to do:
//
// The generation, because a cleanup this node has moved past is refused by the
// fence a moment later without touching a thing; cancelling a newer
// preparation on the way to that refusal would destroy live work in service of
// a command that does nothing.
//
// The status, because a settled preparation's goroutine may still be winding
// down, and cancelling it there turns an ordinary finish into the
// cancelled-preparation teardown — which would race the exact removals the
// caller is about to make.
func (n *Node) cancelPreparation(topicID string, generation uint64) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()

	preparation, held := n.prep[topicID]
	if held && preparation.status == prepPreparing && preparation.generation <= generation {
		preparation.cancel()
	}
}

func (n *Node) topicOperation(topicID string) *contextMutex {
	n.topicOpsMu.Lock()
	defer n.topicOpsMu.Unlock()
	if n.topicOps == nil {
		n.topicOps = map[string]*contextMutex{}
	}
	operation := n.topicOps[topicID]
	if operation == nil {
		operation = &contextMutex{}
		n.topicOps[topicID] = operation
	}
	return operation
}

// UseCleanupProcessEnd replaces process-tree termination for a node. Production
// leaves the default wired by New; tests use this seam to prove custody survives
// a process-table failure that signals nothing.
func (n *Node) UseCleanupProcessEnd(end func(*pty.Process) error) {
	n.cleanupEnd = end
}

// claimCleanupTerminals cancels the topic's preparation and takes removal
// custody of every terminal of the topic.
func (n *Node) claimCleanupTerminals(topicID string) ([]*terminal, <-chan struct{}) {
	n.prepMu.Lock()
	preparation := n.prep[topicID]
	var done <-chan struct{}
	if preparation != nil {
		preparation.cancel()
		done = preparation.done
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	defer n.prepMu.Unlock()

	terms := n.topicTerminalsLocked(topicID)
	for _, term := range terms {
		term.cleanup = true
	}
	delete(n.prep, topicID)
	return terms, done
}

func (n *Node) finishCleanupTerminal(term *terminal) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if current := n.terminals[term.ID]; current == term {
		delete(n.terminals, term.ID)
	}
}

func (n *Node) cleanupVMResources(
	ctx context.Context, topicID string, generation uint64, resources protocol.TopicResources,
) (protocol.CleanupResult, protocol.CleanupResult) {
	if len(resources.VMs) == 0 && len(resources.Snapshots) == 0 {
		return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}, protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	}
	if !validVMIdentities(resources.VMs, topicID, generation, vm.TopicOfSandbox) ||
		!validVMIdentities(resources.Snapshots, topicID, generation, vm.TopicOfSandbox) {
		return cleanupFailure("manifest_mismatch", "the cleanup manifest names a VM outside this topic generation fence", resources.VMs),
			cleanupFailure("manifest_mismatch", "the cleanup manifest names a snapshot outside this topic generation fence", resources.Snapshots)
	}

	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return unavailableCleanup(resources.VMs, "VM"), unavailableCleanup(resources.Snapshots, "snapshot")
	}

	before, err := manager.Inventory(ctx)
	if err != nil {
		return inventoryFailure(resources.VMs, err), inventoryFailure(resources.Snapshots, err)
	}
	vmPresent := map[string]bool{}
	snapshotPresent := map[string]bool{}
	deleteGenerations := map[uint64]bool{}
	for _, identity := range resources.VMs {
		_, retained, _ := vm.TopicOfSandbox(identity)
		deleteGenerations[retained] = true
	}
	for _, identity := range resources.Snapshots {
		_, retained, _ := vm.TopicOfSandbox(identity)
		deleteGenerations[retained] = true
	}
	var unknownVMs, unknownSnapshots []string
	for _, resource := range before {
		if resource.Topic != topicID || resource.Generation > generation {
			continue
		}
		if resource.Sandbox != "" {
			if slices.Contains(resources.VMs, resource.Sandbox) {
				vmPresent[resource.Sandbox] = true
				deleteGenerations[resource.Generation] = true
			} else {
				unknownVMs = append(unknownVMs, resource.Sandbox)
			}
		}
		if resource.Snapshot != "" {
			if slices.Contains(resources.Snapshots, resource.Snapshot) {
				snapshotPresent[resource.Snapshot] = true
				deleteGenerations[resource.Generation] = true
			} else {
				unknownSnapshots = append(unknownSnapshots, resource.Snapshot)
			}
		}
	}
	if len(unknownVMs) != 0 || len(unknownSnapshots) != 0 {
		vmResult := cleanupOutcome(false)
		if len(unknownVMs) != 0 {
			vmResult = cleanupFailure("identity_mismatch", "the node discovered a VM absent from the cleanup manifest", unknownVMs)
		}
		snapshotResult := cleanupOutcome(false)
		if len(unknownSnapshots) != 0 {
			snapshotResult = cleanupFailure("identity_mismatch", "the node discovered a snapshot absent from the cleanup manifest", unknownSnapshots)
		}
		return vmResult, snapshotResult
	}

	generations := slices.Sorted(maps.Keys(deleteGenerations))
	var deleteErrors []error
	for _, retained := range generations {
		if err := manager.Delete(ctx, topicID, retained); err != nil {
			deleteErrors = append(deleteErrors, fmt.Errorf("generation %d: %w", retained, err))
		}
	}
	if len(deleteErrors) == 0 {
		return cleanupOutcome(len(vmPresent) != 0), cleanupOutcome(len(snapshotPresent) != 0)
	}

	joined := errors.Join(deleteErrors...).Error()
	return removalResult(len(vmPresent) != 0, resources.VMs, joined),
		removalResult(len(snapshotPresent) != 0, resources.Snapshots, joined)
}

func validVMIdentities(
	identities []string, topicID string, fence uint64, parse func(string) (string, uint64, bool),
) bool {
	for _, identity := range identities {
		topic, generation, ok := parse(identity)
		if !ok || topic != topicID || generation > fence {
			return false
		}
	}
	return true
}

func unavailableCleanup(identities []string, category string) protocol.CleanupResult {
	if len(identities) == 0 {
		return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	}
	return cleanupFailure("runtime_unavailable", "the sandbox runtime is unavailable, so the "+category+" identities could not be inspected", identities)
}

// unavailableStore refuses a cleanup whose store the node does not have. It
// guards what is still on this node's disk: the minted credentials, the OAuth
// sentinels, the operation output whose tail can carry a credential, and the
// prepared mark that would call the next VM under a reused topic id finished.
// Without the store the node can neither look at those nor delete them, and
// answering Absent would tell the hub the topic is clean while they sit on
// disk. A manifest that names none of that category has nothing to defend, and
// is genuinely absent.
func unavailableStore(identities []string, category string) protocol.CleanupResult {
	if len(identities) == 0 {
		return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	}
	return cleanupFailure(
		"store_unavailable", "the "+category+" store is unavailable, so the named resources could not be removed", identities,
	)
}

func inventoryFailure(identities []string, err error) protocol.CleanupResult {
	if len(identities) == 0 {
		return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	}
	return cleanupFailure("inventory_failed", err.Error(), identities)
}

func removalResult(wasPresent bool, leftovers []string, message string) protocol.CleanupResult {
	if len(leftovers) != 0 {
		return cleanupFailure("remove_failed", message, leftovers)
	}
	return cleanupOutcome(wasPresent)
}

func (n *Node) cleanupPrepared(topicID string, generation uint64, identities []string) protocol.CleanupResult {
	if !validTopicIdentities(identities, topicID, generation) {
		return cleanupFailure("manifest_mismatch", "the cleanup manifest does not name this topic's exact prepared state", slices.Clone(identities))
	}
	prepared := n.preparedMarks()
	if prepared == nil {
		return unavailableStore(identities, "prepared state")
	}
	if len(identities) == 0 {
		identity := protocol.TopicResourceIdentity(topicID, generation)
		present, err := prepared.Held(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		receipt, err := readBootReceipt(prepared, identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		present = present || receipt != nil
		return discoveredCleanup(present, identity, "prepared state")
	}
	removed := false
	for _, identity := range identities {
		present, err := prepared.Held(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		receipt, err := readBootReceipt(prepared, identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		present = present || receipt != nil
		if err := prepared.Clear(identity); err != nil {
			return cleanupFailure("remove_failed", err.Error(), []string{identity})
		}
		if err := clearBootReceipt(prepared, identity); err != nil {
			return cleanupFailure("remove_failed", err.Error(), []string{identity})
		}
		removed = removed || present
	}
	return cleanupOutcome(removed)
}

func (n *Node) cleanupOutput(topicID string, generation uint64, identities []string) protocol.CleanupResult {
	if !validTopicIdentities(identities, topicID, generation) {
		return cleanupFailure("manifest_mismatch", "the cleanup manifest does not name this topic's exact operation output", slices.Clone(identities))
	}
	output := n.OperationOutput()
	if output == nil {
		return unavailableStore(identities, "operation output")
	}
	if len(identities) == 0 {
		identity := protocol.TopicResourceIdentity(topicID, generation)
		present, err := output.Present(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		return discoveredCleanup(present, identity, "operation output")
	}
	removed := false
	for _, identity := range identities {
		present, err := output.Present(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		if err := output.Remove(identity); err != nil {
			return cleanupFailure("remove_failed", err.Error(), []string{identity})
		}
		removed = removed || present
	}
	return cleanupOutcome(removed)
}

func (n *Node) cleanupSigning(ctx context.Context, topicID string, generation uint64, identities []string) protocol.CleanupResult {
	if len(identities) == 0 {
		identity := protocol.TopicResourceIdentity(topicID, generation)
		present := n.sshHeld(identity)
		return discoveredCleanup(present, identity, "SSH agent bridge")
	}
	if !validTopicIdentities(identities, topicID, generation) {
		return cleanupFailure("manifest_mismatch", "the cleanup manifest does not name this topic's exact SSH agent bridge", slices.Clone(identities))
	}
	removed := false
	for _, identity := range identities {
		present := n.sshHeld(identity)
		if err := n.retireSSH(ctx, identity); err != nil {
			return cleanupFailure("ssh_cleanup_unknown", err.Error(), []string{identity})
		}
		removed = present || removed
	}
	return cleanupOutcome(removed)
}

func (n *Node) cleanupSentinels(topicID string, generation uint64, identities []string) protocol.CleanupResult {
	if !validTopicIdentities(identities, topicID, generation) {
		return cleanupFailure("manifest_mismatch", "the cleanup manifest does not name this topic's exact sentinels", slices.Clone(identities))
	}
	_, _, sentinels, _, _, _, _ := n.sandboxManager()
	if sentinels == nil {
		return unavailableStore(identities, "sentinels")
	}
	if len(identities) == 0 {
		identity := protocol.TopicResourceIdentity(topicID, generation)
		held, err := sentinels.Held(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		return discoveredCleanup(len(held) != 0, identity, "sentinels")
	}
	removed := false
	for _, identity := range identities {
		held, err := sentinels.Held(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		if err := sentinels.Delete(identity); err != nil {
			return cleanupFailure("remove_failed", err.Error(), []string{identity})
		}
		// File-only OAuth stores have no native environment custody to retire.
		if grants := n.oauthGrantStore(); grants != nil && grants.RetireOpenCodeCustody != nil {
			if err := grants.RetireOpenCode(identity); err != nil {
				return cleanupFailure("custody_retirement_failed", err.Error(), []string{identity})
			}
		}
		removed = removed || len(held) != 0
	}
	return cleanupOutcome(removed)
}

func (n *Node) cleanupOAuthAfterShutdown(ctx context.Context, topicID string, generation uint64, identities []string) protocol.CleanupResult {
	grants := n.oauthGrantStore()
	// Native custody may be named without a VM in a retried cleanup manifest.
	// Confirm absence from the runtime rather than treating that omission as shutdown.
	if grants != nil && grants.RetireOpenCodeCustody != nil && len(identities) != 0 {
		manager, _, _, _, _, _, _ := n.sandboxManager()
		if manager == nil {
			return cleanupFailure("runtime_unavailable", "sandbox shutdown could not be confirmed", slices.Clone(identities))
		}
		inventory, err := manager.Inventory(ctx)
		if err != nil {
			return cleanupFailure("inventory_failed", err.Error(), slices.Clone(identities))
		}
		for _, resource := range inventory {
			identity := protocol.TopicResourceIdentity(resource.Topic, resource.Generation)
			if resource.Sandbox != "" && slices.Contains(identities, identity) {
				return cleanupFailure("vm_cleanup_failed", "OAuth custody retained because its sandbox still exists", []string{identity})
			}
		}
	}
	return n.cleanupSentinels(topicID, generation, identities)
}

func (n *Node) cleanupMinted(topicID string, generation uint64, identities []string) protocol.CleanupResult {
	if !validTopicIdentities(identities, topicID, generation) {
		return cleanupFailure("manifest_mismatch", "the cleanup manifest does not name this topic's exact minted credentials", slices.Clone(identities))
	}
	minted := n.oauthMintStore()
	if minted == nil {
		return unavailableStore(identities, "minted credentials")
	}
	if len(identities) == 0 {
		identity := protocol.TopicResourceIdentity(topicID, generation)
		held, err := minted.Held(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		return discoveredCleanup(held, identity, "minted credentials")
	}
	removed := false
	for _, identity := range identities {
		held, err := minted.Held(identity)
		if err != nil {
			return cleanupFailure("inspect_failed", err.Error(), []string{identity})
		}
		if err := minted.Delete(identity); err != nil {
			return cleanupFailure("remove_failed", err.Error(), []string{identity})
		}
		removed = removed || held
	}
	return cleanupOutcome(removed)
}

func discoveredCleanup(present bool, identity, category string) protocol.CleanupResult {
	if !present {
		return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	}
	return cleanupFailure("manifest_incomplete", "the node discovered "+category+" absent from the cleanup manifest", []string{identity})
}

func validTopicIdentities(identities []string, topicID string, fence uint64) bool {
	for _, identity := range identities {
		topic, generation, ok := protocol.ParseTopicResourceIdentity(identity)
		if !ok || topic != topicID || generation > fence {
			return false
		}
	}
	return true
}

func cleanupOutcome(removed bool) protocol.CleanupResult {
	if removed {
		return protocol.CleanupResult{Outcome: protocol.CleanupRemoved}
	}
	return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
}

func cleanupFailure(code, message string, leftovers []string) protocol.CleanupResult {
	leftovers = slices.Clone(leftovers)
	slices.Sort(leftovers)
	return protocol.CleanupResult{
		Outcome: protocol.CleanupFailed, Code: code, Message: message, Leftovers: slices.Compact(leftovers),
	}
}

func completeCleanup(ack protocol.CleanupAck) error {
	for _, category := range []struct {
		name   string
		result protocol.CleanupResult
	}{
		{"terminals", ack.Terminals},
		{"VMs", ack.VMs},
		{"snapshots", ack.Snapshots},
		{"prepared state", ack.Prepared},
		{"operation output", ack.Output},
		{"SSH agent bridge", ack.Signing},
		{"sentinels", ack.Sentinels},
		{"minted credentials", ack.Minted},
		{"Docker working disk", ack.DockerWorking},
		{"Docker volumes", ack.DockerVolumes},
	} {
		if category.result.Outcome == protocol.CleanupRemoved || category.result.Outcome == protocol.CleanupAbsent {
			continue
		}
		return fmt.Errorf("%s: %s", category.name, category.result.Message)
	}
	return nil
}

func topicResourcesEmpty(resources protocol.TopicResources) bool {
	return len(resources.Terminals) == 0 && len(resources.VMs) == 0 && len(resources.Snapshots) == 0 &&
		len(resources.Prepared) == 0 && len(resources.Output) == 0 && len(resources.Signing) == 0 &&
		len(resources.Sentinels) == 0 && len(resources.Minted) == 0 &&
		len(resources.DockerWorking) == 0 && len(resources.DockerVolumes) == 0
}
