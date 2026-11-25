package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// ManagedSandboxStorage is the executor's disk custody and VM maintenance surface.
// It is operator-only; guest requests cannot configure or reclaim disks.
type ManagedSandboxStorage interface {
	SetStoragePreparedHandler(func(context.Context, string, uint64, protocol.SandboxStorageObservation) error)
	ConfigureStorage(context.Context, string, uint64, uint64, protocol.SandboxStorageCommand) error
	ObserveStorage(context.Context, string, uint64) (protocol.SandboxStorageObservation, error)
	ReclaimDockerWorking(context.Context, string, uint64) error
	PurgeDockerData(context.Context, string, uint64) error
	ForceStop(context.Context, string, uint64) error
	CleanupDockerStorage(context.Context, string, uint64, []string, []string) (protocol.CleanupResult, protocol.CleanupResult)
}

// UseSandboxStoragePersistence makes volume provisioning acknowledged by hubd
// before any guest workload can write to the new retained store.
func (n *Node) UseSandboxStoragePersistence(persist func(context.Context, protocol.SandboxStorageReport) error) error {
	manager, err := n.managedStorageManager()
	if err != nil {
		return err
	}
	if n.lifecycle == nil || persist == nil {
		return errors.New("managed storage requires hub persistence")
	}
	n.lifecycle.persistStorage = persist
	manager.SetStoragePreparedHandler(n.acknowledgePreparedStorage)
	return nil
}

func (n *Node) acknowledgePreparedStorage(ctx context.Context, topic string, generation uint64, observation protocol.SandboxStorageObservation) error {
	custody, held := n.heldOperation(topic)
	// Defend durable volume ownership: provisioning must have matching hub operation custody.
	if held == nil || held.Generation != generation || custody.persistStorage == nil {
		return errors.New("volume provisioning has no durable hub custody")
	}
	custody.mu.Lock()
	custody.storageSeq[topic]++
	seq := custody.storageSeq[topic]
	custody.mu.Unlock()
	return custody.persistStorage(ctx, protocol.SandboxStorageReport{
		TopicID: topic, OperationID: held.OperationID, Generation: generation,
		Daemon: n.InstanceID(), Seq: seq, Observation: observation,
	})
}

const (
	storageObservationInterval = 15 * time.Second
	storageObservationBudget   = 10 * time.Second
)

// UseSandboxStorageReporting wires timestamped observations before serving starts.
func (n *Node) UseSandboxStorageReporting(announce func(protocol.SandboxStorageReport)) {
	if n.lifecycle != nil {
		n.lifecycle.announceStorage = announce
	}
}

// StartSandboxStorageObservations refreshes existing topic disks, including stopped
// disks. Guest usage is unavailable when stopped; viewing never starts execution.
func (n *Node) StartSandboxStorageObservations(ctx context.Context) {
	if n.lifecycle == nil || n.lifecycle.announceStorage == nil {
		return
	}
	n.preps.Add(1)
	go func() {
		defer n.preps.Done()
		ticker := time.NewTicker(storageObservationInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-n.lifecycleCtx.Done():
				return
			case <-ticker.C:
				n.sampleManagedStorage(ctx)
			}
		}
	}()
}

func (n *Node) sampleManagedStorage(ctx context.Context) {
	n.prepMu.Lock()
	topics := make(map[string]uint64)
	for topic, preparation := range n.prep {
		if preparation.status == prepReady || preparation.status == prepArchived {
			topics[topic] = preparation.generation
		}
	}
	n.prepMu.Unlock()
	for topic, generation := range topics {
		func() {
			ctx, cancel := context.WithTimeout(ctx, storageObservationBudget)
			defer cancel()
			lock := n.topicOperation(topic)
			if err := lock.LockContext(ctx); err != nil {
				return
			}
			defer lock.Unlock()
			record, _, err := n.lifecycle.store.Read(topic)
			if err != nil {
				n.log().Warn("read storage observation custody", "topic", topic, "error", err)
				return
			}
			// Defend current execution: periodic reads do not report across an in-flight operation.
			if record.Current != nil || record.LastApplied == nil || record.LastApplied.Generation != generation {
				return
			}
			manager, err := n.managedStorageManager()
			if err != nil {
				return
			}
			observation, err := manager.ObserveStorage(ctx, topic, generation)
			if err != nil {
				n.log().Warn("observe sandbox storage", "topic", topic, "error", err)
				return
			}
			n.lifecycle.mu.Lock()
			n.lifecycle.storageSeq[topic]++
			seq := n.lifecycle.storageSeq[topic]
			n.lifecycle.mu.Unlock()
			n.lifecycle.announceStorage(protocol.SandboxStorageReport{
				TopicID: topic, OperationID: record.LastApplied.OperationID,
				Generation: generation, Daemon: n.InstanceID(), Seq: seq, Observation: observation,
			})
		}()
	}
}

func (n *Node) managedStorageManager() (ManagedSandboxStorage, error) {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	managed, ok := manager.(ManagedSandboxStorage)
	// Defend the caller: an executor without disk custody cannot perform managed operations.
	if !ok {
		return nil, errors.New("this executor has no managed sandbox storage")
	}
	return managed, nil
}

func (n *Node) cleanupManagedStorage(ctx context.Context, topic string, generation uint64, resources protocol.TopicResources, vmResult protocol.CleanupResult) (protocol.CleanupResult, protocol.CleanupResult) {
	working, volumes := cleanupOutcome(false), cleanupOutcome(false)
	if len(resources.DockerWorking) == 0 && len(resources.DockerVolumes) == 0 {
		return working, volumes
	}
	// Defend mounted data: failed VM cleanup never authorizes deleting writable disk artifacts.
	if vmResult.Outcome != protocol.CleanupRemoved && vmResult.Outcome != protocol.CleanupAbsent {
		if len(resources.DockerWorking) != 0 {
			working = cleanupFailure("shutdown_unconfirmed", "VM removal was not confirmed", resources.DockerWorking)
		}
		if len(resources.DockerVolumes) != 0 {
			volumes = cleanupFailure("shutdown_unconfirmed", "VM removal was not confirmed", resources.DockerVolumes)
		}
		return working, volumes
	}
	manager, err := n.managedStorageManager()
	if err != nil {
		if len(resources.DockerWorking) != 0 {
			working = cleanupFailure("runtime_unavailable", err.Error(), resources.DockerWorking)
		}
		if len(resources.DockerVolumes) != 0 {
			volumes = cleanupFailure("runtime_unavailable", err.Error(), resources.DockerVolumes)
		}
		return working, volumes
	}
	return manager.CleanupDockerStorage(ctx, topic, generation, resources.DockerWorking, resources.DockerVolumes)
}

// ObserveSandboxStorage reads only an existing generation. It never creates or boots a VM.
func (n *Node) ObserveSandboxStorage(ctx context.Context, topic string, generation uint64) (protocol.SandboxStorageObservation, error) {
	operation := n.topicOperation(topic)
	if err := operation.LockContext(ctx); err != nil {
		return protocol.SandboxStorageObservation{}, err
	}
	defer operation.Unlock()
	manager, err := n.managedStorageManager()
	if err != nil {
		return protocol.SandboxStorageObservation{}, err
	}
	if n.lifecycle != nil {
		record, _, err := n.lifecycle.store.Read(topic)
		if err != nil {
			return protocol.SandboxStorageObservation{}, fmt.Errorf("read custody of topic %s: %w", topic, err)
		}
		// Defend generation ownership: a stale read must not inspect a replacement environment.
		if record.Current != nil && record.Current.Generation != generation || record.LastApplied != nil && record.LastApplied.Generation > generation {
			return protocol.SandboxStorageObservation{}, ErrStaleCleanup
		}
	}
	observation, err := manager.ObserveStorage(ctx, topic, generation)
	if err != nil {
		return observation, fmt.Errorf("observe storage of topic %s: %w", topic, err)
	}
	return observation, nil
}

func (n *Node) cancelManagedSuspend(topic string, generation uint64) {
	_, held := n.heldOperation(topic)
	if held == nil || held.Kind != string(protocol.OperationSuspend) || held.Generation != generation {
		return
	}
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if p := n.prep[topic]; p != nil && p.generation == generation && p.status == prepStopping {
		p.cancel()
	}
}

// The topic operation lock is held through shutdown, publication and reclamation.
// A suspend stops the topic's processes before the VM stops.
func (n *Node) runManagedStorageLifecycle(command protocol.LifecycleCommand) {
	// Defend accepted authority; a project file cannot supply managed settings.
	if command.SandboxStorage == nil || command.Revision == 0 {
		n.refuseLifecycleCommand(command, "managed storage requires ordered settings custody")
		return
	}
	manager, err := n.managedStorageManager()
	if err != nil {
		n.refuseLifecycleCommand(command, err.Error())
		return
	}
	ctx, cancel := context.WithCancel(n.lifecycleCtx)
	defer cancel()
	// Every managed operation on a built topic leaves its root running or
	// filed, and none may report success over a runtime home that holds
	// neither: hubd would file a topic whose data is gone as available.
	// Checked before anything is stopped or reclaimed. A topic whose first
	// preparation never made a VM has no prepared mark and is not lost.
	if missing := n.missingEnvironment(ctx, command.TopicID, command.Generation); missing != nil {
		n.failManagedLifecycle(ctx, command, errors.New(missing.Message))
		return
	}
	if command.Kind == protocol.OperationActivate {
		n.finishManagedLifecycle(ctx, command, manager, nil)
		return
	}
	if err := n.registerManagedStop(command, cancel); err != nil {
		n.refuseLifecycleCommand(command, err.Error())
		return
	}
	// Registration precedes the final fence check. Activation either cancels this
	// context or has already written the durable revision this check observes.
	if n.lifecycleCommandFenced(command) || ctx.Err() != nil {
		n.failManagedLifecycle(ctx, command, ErrStaleCleanup)
		return
	}
	if err := manager.ConfigureStorage(ctx, command.TopicID, command.Generation, command.Revision, *command.SandboxStorage); err != nil {
		n.failManagedLifecycle(ctx, command, err)
		return
	}
	identity := protocol.TopicResourceIdentity(command.TopicID, command.Generation)
	n.mu.Lock()
	ssh := n.sshBindings[identity]
	if ssh != nil {
		ssh.retired.Store(true)
	}
	n.mu.Unlock()
	writer := n.startOperationOutput(command.TopicID, command.Generation)
	if writer != nil {
		writer.Write([]byte("stopping sandbox agents and terminals\n"))
		defer n.finishOperationOutput(command.TopicID, writer)
	}
	// Configure is read-only, but can take time; check cancellation before processes stop.
	if ctx.Err() != nil || n.lifecycleCommandFenced(command) {
		n.failManagedLifecycle(ctx, command, ErrStaleCleanup)
		return
	}
	n.lifecyclePhase(command.TopicID, "stopping sandbox agents and terminals")
	if err := n.stopManagedTopicProcesses(command.TopicID); err != nil {
		n.failManagedLifecycle(ctx, command, err)
		return
	}
	// Defend reactivation: cancellation before shutdown never enters reclamation.
	if err := ctx.Err(); err != nil {
		n.failManagedLifecycle(ctx, command, err)
		return
	}
	n.lifecyclePhase(command.TopicID, "stopping sandbox and retaining storage")
	// What the disks were before the deletion is the only way to tell a disk
	// this operation removed from one the store never held: hubd's cleanup
	// proof distinguishes removed from absent, and an observation afterwards
	// reads the same nothing for both.
	var before *protocol.SandboxStorageObservation
	if command.Kind == protocol.OperationSuspend || command.Kind == protocol.OperationDeleteDockerData {
		observed, observeErr := manager.ObserveStorage(ctx, command.TopicID, command.Generation)
		if observeErr != nil {
			n.failManagedLifecycle(ctx, command, fmt.Errorf("observe storage before reclamation: %w", observeErr))
			return
		}
		before = &observed
	}
	switch command.Kind {
	case protocol.OperationSuspend:
		err = manager.ReclaimDockerWorking(ctx, command.TopicID, command.Generation)
	case protocol.OperationDeleteDockerData:
		err = manager.PurgeDockerData(ctx, command.TopicID, command.Generation)
	case protocol.OperationForceStop:
		err = manager.ForceStop(ctx, command.TopicID, command.Generation)
	}
	if err != nil {
		if writer != nil {
			writer.Write([]byte(err.Error() + "\n"))
		}
		n.failManagedLifecycle(ctx, command, err)
		return
	}
	// Confirmed whole-VM shutdown settles any previously unacknowledged SSH helper exit.
	n.sshVMReplaced(identity, ssh)
	n.finishManagedLifecycle(ctx, command, manager, before)
}

// managedCleanupAck is the proof hubd pinned at IntendLifecycle: the exact
// Docker disks a suspend or a delete-docker-data had to remove, every other
// category absent because this operation was never asked for one. A disk still
// on the host after the reclamation is a failed operation, not a proof.
func managedCleanupAck(
	command protocol.LifecycleCommand, before, after protocol.SandboxStorageObservation,
) (protocol.CleanupAck, error) {
	absent := cleanupOutcome(false)
	ack := protocol.CleanupAck{
		TopicID: command.TopicID, OperationID: command.OperationID, Generation: command.Generation,
		Terminals: absent, VMs: absent, Snapshots: absent, Prepared: absent, Output: absent,
		Signing: absent, Sentinels: absent, Minted: absent,
		DockerWorking: absent, DockerVolumes: absent,
		CompletedAt: time.Now().UTC(),
	}
	disk := func(identity string, was, is protocol.SandboxDiskObservation) (protocol.CleanupResult, error) {
		if is.HostAllocatedBytes != nil {
			return protocol.CleanupResult{}, fmt.Errorf("the %s disk is still on the host", identity)
		}
		return cleanupOutcome(was.HostAllocatedBytes != nil), nil
	}
	working, err := disk(command.SandboxStorage.WorkingIdentity, before.Working, after.Working)
	if err != nil {
		return protocol.CleanupAck{}, err
	}
	ack.DockerWorking = working
	if command.Kind == protocol.OperationDeleteDockerData {
		volumes, err := disk(command.SandboxStorage.VolumeIdentity, before.Volumes, after.Volumes)
		if err != nil {
			return protocol.CleanupAck{}, err
		}
		ack.DockerVolumes = volumes
	}
	return ack, nil
}

func (n *Node) registerManagedStop(command protocol.LifecycleCommand, cancel context.CancelFunc) error {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	p := n.prep[command.TopicID]
	if p != nil && p.generation != command.Generation {
		return fmt.Errorf("%w: managed storage command is for a different environment generation", ErrStaleCleanup)
	}
	if p == nil {
		p = &sandboxPrep{generation: command.Generation, checkout: command.Dir, project: command.Project, repositorySource: command.Source}
		n.prep[command.TopicID] = p
	}
	p.status, p.cancel = prepStopping, cancel
	return nil
}

func (n *Node) stopManagedTopicProcesses(topic string) error {
	n.mu.Lock()
	var processes []*pty.Process
	for _, term := range n.topicTerminalsLocked(topic) {
		processes = append(processes, term.live)
	}
	n.mu.Unlock()
	var failures []error
	for _, process := range processes {
		if err := n.cleanupEnd(process); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (n *Node) managedRetainedState(ctx context.Context, topic string, generation uint64) protocol.LifecycleState {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	state, err := manager.State(ctx, topic, generation)
	if err != nil {
		return ""
	}
	switch state {
	case vm.StateRunning:
		return protocol.LifecycleReady
	case vm.StateArchived:
		return protocol.LifecycleStopped
	default:
		return ""
	}
}

func (n *Node) setManagedRetained(topic string, generation uint64, state protocol.LifecycleState) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	p := n.prep[topic]
	if p == nil || p.generation != generation {
		return
	}
	switch state {
	case protocol.LifecycleReady:
		p.status = prepReady
	case protocol.LifecycleStopped:
		p.status = prepArchived
		p.mcpCredential = ""
	default:
		p.status = prepFailed
	}
}

func (n *Node) failManagedLifecycle(ctx context.Context, command protocol.LifecycleCommand, failure error) {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), storageObservationBudget)
	defer cancel()
	retained := n.managedRetainedState(check, command.TopicID, command.Generation)
	n.setManagedRetained(command.TopicID, command.Generation, retained)
	n.lifecycleFailedRetaining(command.TopicID, failure.Error(), retained, command.OperationID)
}

func (n *Node) finishManagedLifecycle(
	ctx context.Context, command protocol.LifecycleCommand, manager ManagedSandboxStorage,
	before *protocol.SandboxStorageObservation,
) {
	retained := n.managedRetainedState(ctx, command.TopicID, command.Generation)
	n.setManagedRetained(command.TopicID, command.Generation, retained)
	observation, err := manager.ObserveStorage(ctx, command.TopicID, command.Generation)
	if err != nil {
		n.failManagedLifecycle(ctx, command, fmt.Errorf("observe retained storage: %w", err))
		return
	}
	var cleanup *protocol.CleanupAck
	if before != nil {
		ack, err := managedCleanupAck(command, *before, observation)
		if err != nil {
			n.failManagedLifecycle(ctx, command, err)
			return
		}
		cleanup = &ack
	}
	custody, held := n.heldOperation(command.TopicID)
	if held == nil || held.OperationID != command.OperationID {
		return
	}
	if err := custody.store.Complete(command.TopicID, LastApplied{
		OperationID: held.OperationID, Generation: held.Generation,
		Revision: held.Revision,
		Outcome:  string(protocol.OperationSucceeded), Retained: string(retained),
		SandboxStorage: &observation, AppliedAt: time.Now().UTC(),
	}); err != nil {
		n.log().Error("persist managed storage completion", "topic", command.TopicID, "error", err)
		return
	}
	// A success carries no retained evidence: hubd derives the settled state
	// from the operation's kind. Retained rides only a failure, through
	// lifecycleFailedRetaining, where it names the form that survived.
	n.announceLifecycle(custody, command.TopicID, held, protocol.LifecycleProgressReport{
		Status: protocol.OperationSucceeded, SandboxStorage: &observation, Cleanup: cleanup,
	})
	n.forgetLifecyclePhase(custody, command.TopicID)
	n.forgetLifecycleSeq(custody, command.OperationID)
	n.forgetLifecycleWarnings(custody, command.TopicID)
}
