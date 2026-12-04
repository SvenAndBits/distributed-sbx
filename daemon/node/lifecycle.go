package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The node's half of durable lifecycle: custody of the hub's commands,
// command-driven environment preparation, and reports bound to that work.
//
// The binding is to whatever settles the topic's environment, not to one
// caller: a reset issued while the command is held completes it with the
// reset's outcome, because the operation asked for a settled environment and
// that is what settled it. And the binding is this daemon's alone — a
// command a previous instance accepted is not resumed, reported against or
// completed here; reconnect reconciliation answers for interrupted work.

// lifecycleCustody is everything the binding needs, set once by
// UseLifecycleCustody before serving starts.
type lifecycleCustody struct {
	store lifecycleAcceptanceStore
	// announce sends one progress report toward the hub, or nil on a node
	// with no hub to tell — custody still advances, reports go nowhere.
	announce func(protocol.LifecycleProgressReport)
	// announceIdle sends autonomous idle-stop evidence separately from
	// operation progress: it has no operation id and its own sequence.
	announceIdle    func(protocol.LifecycleIdleStopReport)
	announceStorage func(protocol.SandboxStorageReport)
	persistStorage  func(context.Context, protocol.SandboxStorageReport) error
	storageSeq      map[string]uint64

	mu sync.Mutex
	// seq is the next per-operation report sequence, keyed by operation id.
	// In memory only: a daemon that restarts mid-operation does not resume
	// it — reconnect reconciliation answers for it instead — so a fresh
	// sequence never continues an old daemon's.
	seq map[string]uint64
	// phase is the last fine phase reported per topic — what the failure
	// report says the work died at — so the stream of
	// fine-grained progress callbacks becomes one report per durable fact.
	phase map[string]string
	// warnings is what the operation in flight is proceeding despite, per
	// topic — recomputed whole every time the node reads the project's
	// config, so it is replaced rather than appended to. Every report for the
	// topic carries the current set, which is how one clears: the hub's copy
	// is only ever what the last report said.
	warnings map[string][]string
	// reconcileSeq is the per-topic snapshot sequence of this daemon's
	// reconciliation answers.
	reconcileSeq map[string]uint64
	// idleSeq is this daemon's per-topic autonomous state sequence.
	idleSeq map[string]uint64
}

type lifecycleAcceptanceStore interface {
	Accept(string, Acceptance) error
	Run(string, string) error
	RecordCleanup(string, string, protocol.CleanupAck) error
	Complete(string, LastApplied) error
	FenceCleanup(string, DeletionFence) error
	FenceActivation(string, uint64, uint64) error
	Read(string) (TopicAcceptance, bool, error)
}

type projectCheckout interface {
	EnsureAt(context.Context, protocol.ProjectDescriptor, *protocol.RepositorySource, string) (string, bool, error)
}

// UseLifecycleCustody wires the durable acceptance store and the way progress
// reports leave the machine. Called once before serving starts.
func (n *Node) UseLifecycleCustody(store lifecycleAcceptanceStore, announce func(protocol.LifecycleProgressReport)) {
	n.lifecycle = &lifecycleCustody{
		store: store, announce: announce,
		seq: map[string]uint64{}, phase: map[string]string{},
		warnings:     map[string][]string{},
		storageSeq:   map[string]uint64{},
		reconcileSeq: map[string]uint64{}, idleSeq: map[string]uint64{},
	}
}

// UseLifecycleIdleStopReporting wires the autonomous idle-stop reporter. It is
// separate from operation progress because an idle stop has no operation id.
func (n *Node) UseLifecycleIdleStopReporting(announce func(protocol.LifecycleIdleStopReport)) {
	if n.lifecycle != nil {
		n.lifecycle.announceIdle = announce
	}
}

// UseProjects wires the checkout manager shared with project preflight.
func (n *Node) UseProjects(checkout projectCheckout) {
	n.projects = checkout
}

// AcceptLifecycleCommand takes one hub-issued command into durable running
// custody, idempotently, before anything executes. The exact identities a
// sandboxed operation intends to create are named here, before any of them
// exists, so cleanup never has to guess.
func (n *Node) AcceptLifecycleCommand(command protocol.LifecycleCommand) error {
	custody := n.lifecycle
	if custody == nil {
		return errors.New("this node holds no lifecycle custody store")
	}
	// Every topic runs in a sandbox: a node without the VM runtime can run no
	// topic, and nothing falls back to this host.
	if !n.SandboxCapable() {
		return fmt.Errorf("%w: this node cannot run sandboxes", ErrInvalid)
	}
	// The check and the registration share prepMu with StopSandboxes, so a
	// command is either refused or covered by the stop.
	if !n.beginLifecycleCommand(command.TopicID) {
		return ErrStopping
	}
	started := false
	defer func() {
		if !started {
			n.endLifecycleCommand(command.TopicID)
		}
	}()
	if command.Kind == protocol.OperationActivate {
		if err := custody.store.FenceActivation(command.TopicID, command.Generation, command.Revision); err != nil {
			return fmt.Errorf("fence activation of topic %s: %w", command.TopicID, err)
		}
		n.cancelManagedSuspend(command.TopicID, command.Generation)
		operation := n.topicOperation(command.TopicID)
		operation.Lock()
		defer operation.Unlock()
	}

	resources, err := intendedResources(command)
	if err != nil {
		return err
	}

	// Caller validation: only ad-hoc sandboxes have no host checkout.
	if command.Dir == "" && (command.Project != (protocol.ProjectDescriptor{}) || command.Repo != "") {
		return fmt.Errorf("%w: a lifecycle command needs the project directory", ErrInvalid)
	}
	needsSource := command.Kind == protocol.OperationPrepare || command.Kind == protocol.OperationRestart || command.Kind == protocol.OperationRecreate
	// Caller validation: ad-hoc topics have no repository descriptor; supplied
	// identities and repository-bound topics still require a complete identity.
	if command.Project != (protocol.ProjectDescriptor{}) || command.Repo != "" {
		if err := command.Project.Validate(); err != nil {
			return fmt.Errorf("%w: lifecycle project: %w", ErrInvalid, err)
		}
	}
	if command.Source != nil {
		// Caller validation: a trusted hub must still bind URLs to this command's
		// namespace before they select an identity or add network authority.
		if err := command.Source.ValidateProject(command.Project); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	// Caller validation: repository access needs provider-approved endpoints.
	// Cleanup, activation and relay maintenance use pinned local state instead;
	// they must remain possible without refreshing repository metadata.
	if needsSource && command.Project.Provider == "gitlab" && command.Source == nil {
		return fmt.Errorf("%w: GitLab repository access requires repository source metadata", ErrInvalid)
	}
	if (command.Kind == protocol.OperationPrepare || command.Kind == protocol.OperationRestart || command.Kind == protocol.OperationRecreate) && command.EffectiveSandboxConfig == nil {
		return fmt.Errorf("%w: the hub supplied no effective sandbox configuration", ErrInvalid)
	}
	start, err := func() (bool, error) {
		// Keep acceptance and its running transition indivisible to this
		// daemon's reconciliation reads. Only a failed transition may leave an
		// accepted record for inventory to judge as unstarted.
		custody.mu.Lock()
		defer custody.mu.Unlock()

		if err := custody.store.Accept(command.TopicID, Acceptance{
			OperationID:    command.OperationID,
			Kind:           string(command.Kind),
			Generation:     command.Generation,
			Revision:       command.Revision,
			SandboxStorage: command.SandboxStorage,
			Source:         command.Source,
			ProfileHash:    command.ProfileHash,
			Daemon:         n.InstanceID(),
			Resources:      resources,
			Cleanup:        command.Cleanup,
			AcceptedAt:     time.Now().UTC(),
		}); err != nil {
			return false, fmt.Errorf("accepting lifecycle command %s: %w", command.OperationID, err)
		}

		record, _, err := custody.store.Read(command.TopicID)
		if err != nil {
			return false, fmt.Errorf("reading lifecycle command %s after acceptance: %w", command.OperationID, err)
		}
		if record.Current == nil ||
			record.Current.OperationID != command.OperationID || record.Current.Daemon != n.InstanceID() {
			return false, nil
		}
		if record.Current.Status == AcceptanceRunning {
			// Redelivery acknowledges custody already executing under this
			// daemon; starting it again would duplicate command side effects.
			return false, nil
		}
		if err := custody.store.Run(command.TopicID, command.OperationID); err != nil {
			return false, fmt.Errorf("starting lifecycle command %s: %w", command.OperationID, err)
		}
		return true, nil
	}()
	if err != nil || !start {
		return err
	}

	started = true
	n.preps.Add(1)
	go func() {
		defer n.preps.Done()
		defer n.endLifecycleCommand(command.TopicID)
		defer n.EndCheckoutRead(command.OperationID)
		if n.beforeLifecycleOperationLock != nil {
			n.beforeLifecycleOperationLock(command.TopicID)
		}
		topicOperation := n.topicOperation(command.TopicID)
		topicOperation.Lock()
		defer topicOperation.Unlock()
		if n.lifecycleCommandFenced(command) {
			return
		}
		if command.Kind == protocol.OperationActivate && command.Project != (protocol.ProjectDescriptor{}) {
			// Activation retains the existing snapshot rather than copying source.
			// Keep its node-side environment reads in the shared checkout interval.
			checkout := n.checkoutLock(command.Dir)
			checkout.RLock()
			defer checkout.RUnlock()
		}
		switch command.Kind {
		case protocol.OperationRearmRelay:
			n.rearmGuestRelay(command)
		case protocol.OperationPrepare:
			n.prepareLifecycle(command)
		case protocol.OperationRestart:
			// No phase announced here: the restart reports its own steps from
			// the goroutine that runs them, starting at "updating the
			// checkout". Announcing a preparation's first step in front of them
			// would put the operation on a step list it never walks.
			if err := n.SoftResetTopic(protocol.TopicResetCommand{
				Project: command.Project, Source: command.Source,
				Relay: command.Relay, RelayTLS: command.RelayTLS,
				TopicID: command.TopicID, Generation: command.Generation, Mode: "soft", Dir: command.Dir,
				EffectiveSandboxConfig: command.EffectiveSandboxConfig, MCP: command.MCP, ClaudeDesktop: command.ClaudeDesktop,
			}); err != nil {
				n.refuseLifecycleCommand(command, err.Error())
			} else {
				n.waitForLifecyclePreparation(command.TopicID, command.Generation)
			}
		case protocol.OperationRecreate:
			n.lifecyclePhase(command.TopicID, protocol.PhaseCreatingVM)
			if err := n.hardResetTopic(protocol.TopicResetCommand{
				Project: command.Project, Source: command.Source,
				Relay: command.Relay, RelayTLS: command.RelayTLS,
				TopicID: command.TopicID, Generation: command.Generation, Mode: "hard", Dir: command.Dir,
				Cleanup: command.Cleanup, ImageTag: command.ImageTag,
				EffectiveSandboxConfig: command.EffectiveSandboxConfig, MCP: command.MCP, ClaudeDesktop: command.ClaudeDesktop,
			}); err != nil {
				n.refuseLifecycleCommand(command, err.Error())
			} else {
				n.waitForLifecyclePreparation(command.TopicID, command.Generation)
			}
		case protocol.OperationSuspend, protocol.OperationActivate, protocol.OperationDeleteDockerData, protocol.OperationForceStop:
			n.runManagedStorageLifecycle(command)
		default:
			n.refuseLifecycleCommand(command, fmt.Sprintf("unknown lifecycle operation %q", command.Kind))
		}
	}()

	return nil
}

// beginLifecycleCommand registers a lifecycle command for StopSandboxes, or
// reports false when the node is already stopping its sandboxes.
func (n *Node) beginLifecycleCommand(topic string) bool {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if n.stoppingSandboxes {
		return false
	}
	if n.lifecycleInFlight == nil {
		n.lifecycleInFlight = map[string]*lifecycleCommands{}
	}
	inFlight := n.lifecycleInFlight[topic]
	if inFlight == nil {
		inFlight = &lifecycleCommands{ended: make(chan struct{})}
		n.lifecycleInFlight[topic] = inFlight
	}
	inFlight.count++
	return true
}

// lifecycleCommands is one topic's entry in lifecycleInFlight. ended closes
// when its last command ends.
type lifecycleCommands struct {
	count int
	ended chan struct{}
}

func (n *Node) endLifecycleCommand(topic string) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	inFlight := n.lifecycleInFlight[topic]
	if inFlight.count--; inFlight.count == 0 {
		close(inFlight.ended)
		delete(n.lifecycleInFlight, topic)
	}
}

func (n *Node) lifecycleCommandFenced(command protocol.LifecycleCommand) bool {
	if n.lifecycleCommandDeleted(command.TopicID, command.Generation) {
		return true
	}
	record, _, err := n.lifecycle.store.Read(command.TopicID)
	// Defend disk custody when persistence cannot establish the accepted revision.
	return err != nil || command.Revision < record.FenceRevision
}

// refuseLifecycleCommand fails a command the node turned down before any work
// began — an incapable node, a malformed reset, an operation it does not know.
// No preparation ran, so nothing opened the operation's output file; it is
// opened here for the one line, because the dialog reads the tail and a
// refusal that is only in the durable record leaves the tail empty at exactly
// the moment it is being read.
func (n *Node) refuseLifecycleCommand(command protocol.LifecycleCommand, message string) {
	if writer := n.startOperationOutput(command.TopicID, command.Generation); writer != nil {
		writer.Write([]byte(message + "\n"))
		n.finishOperationOutput(command.TopicID, writer)
	}
	n.lifecycleFailed(command.TopicID, message)
}

func (n *Node) lifecycleCommandDeleted(topicID string, generation uint64) bool {
	custody := n.lifecycle
	if custody == nil {
		return false
	}
	custody.mu.Lock()
	defer custody.mu.Unlock()
	record, _, err := custody.store.Read(topicID)
	if err != nil {
		n.log().Warn("could not check a lifecycle command's deletion fence", "topic", topicID, "error", err)
		return true
	}
	return record.Deletion != nil && generation <= record.Deletion.Generation
}

func (n *Node) waitForLifecyclePreparation(topicID string, generation uint64) {
	n.prepMu.Lock()
	preparation := n.prep[topicID]
	if preparation == nil || preparation.generation != generation {
		n.prepMu.Unlock()
		return
	}
	done := preparation.done
	n.prepMu.Unlock()
	if done != nil {
		<-done
	}
}

// prepareLifecycle builds the topic's VM. It finishes at ready with no
// terminal open.
func (n *Node) prepareLifecycle(command protocol.LifecycleCommand) {
	n.lifecyclePhase(command.TopicID, protocol.PhaseCreatingVM)

	ctx, cancel := context.WithCancel(context.Background())
	preparation := &sandboxPrep{
		project:          command.Project,
		mcpCredential:    newMCPCredential(),
		repositorySource: command.Source,
		effective:        command.EffectiveSandboxConfig,
		relay:            command.Relay,
		relayTLS:         command.RelayTLS,
		vaultOperationID: command.OperationID,
		vaultIncarnation: newID("vmi"),
		status:           prepPreparing, phase: protocol.PhaseCreatingVM, checkout: command.Dir,
		generation:      command.Generation,
		imageTag:        command.ImageTag,
		hubMCP:          command.MCP,
		claudeDesktop:   command.ClaudeDesktop,
		managedStorage:  command.SandboxStorage,
		managedRevision: command.Revision,
		cancel:          cancel, done: make(chan struct{}),
	}
	n.prepMu.Lock()
	if n.prep[command.TopicID] != nil {
		n.prepMu.Unlock()
		cancel()
		n.lifecycleFailed(command.TopicID, "the sandbox environment already exists on this node")
		return
	}
	n.prep[command.TopicID] = preparation
	n.prepMu.Unlock()
	defer close(preparation.done)
	n.prepareSandbox(ctx, command.TopicID, command.Dir, preparation)
}

// intendedResources is the exact identities a command will create. Resource
// names are deterministic per topic generation.
func intendedResources(command protocol.LifecycleCommand) (protocol.TopicResources, error) {
	sandboxName, err := vm.SandboxName(command.TopicID, command.Generation)
	if err != nil {
		return protocol.TopicResources{}, fmt.Errorf("naming the intended VM: %w", err)
	}
	snapshotName, err := vm.SandboxName(command.TopicID, command.Generation)
	if err != nil {
		return protocol.TopicResources{}, fmt.Errorf("naming the intended snapshot: %w", err)
	}

	identity := protocol.TopicResourceIdentity(command.TopicID, command.Generation)
	resources := protocol.TopicResources{
		VMs:       []string{sandboxName},
		Snapshots: []string{snapshotName},
		Prepared:  []string{identity},
		Output:    []string{identity},
		Signing:   []string{identity},
		Sentinels: []string{identity},
		Minted:    []string{identity},
	}
	if storage := command.SandboxStorage; storage != nil {
		resources.DockerWorking = []string{storage.WorkingIdentity}
		resources.DockerVolumes = []string{storage.VolumeIdentity}
	}
	return resources, nil
}

// lifecyclePhase reports one durable preparation phase — the finest in hand,
// a setup command's own words included — against the held operation, once per
// phase. The command has already advanced to running before this is called.
func (n *Node) lifecyclePhase(topicID, phase string) {
	custody := n.lifecycle
	if custody == nil {
		return
	}
	// Deduplicated before custody is read: this path runs for every output
	// chunk a build emits, and the store is a file.
	custody.mu.Lock()
	if custody.phase[topicID] == phase {
		custody.mu.Unlock()

		return
	}
	custody.phase[topicID] = phase
	custody.mu.Unlock()

	_, held := n.heldOperation(topicID)
	if held == nil {
		return
	}

	n.announceLifecycle(custody, topicID, held, protocol.LifecycleProgressReport{
		Status: protocol.OperationRunning,
		Phase:  phase,
	})
}

// lifecycleSucceeded completes the held operation with the ready evidence and
// the profile the preparation was built from.
func (n *Node) lifecycleSucceeded(
	topicID string, declared *protocol.ExecutionProfile, digest, baseVersion string,
) {
	custody, held := n.heldOperation(topicID)
	if held == nil {
		if custody := n.lifecycle; custody != nil {
			n.forgetLifecyclePhase(custody, topicID)
			n.forgetLifecycleWarnings(custody, topicID)
		}
		return
	}

	var observation *protocol.SandboxStorageObservation
	if held.SandboxStorage != nil {
		manager, err := n.managedStorageManager()
		if err != nil {
			n.lifecycleFailed(topicID, err.Error())
			return
		}
		observed, err := manager.ObserveStorage(n.lifecycleCtx, topicID, held.Generation)
		if err != nil {
			n.lifecycleFailed(topicID, "observe applied managed storage: "+err.Error())
			return
		}
		observation = &observed
	}
	var relayExpiry string
	var relayProxy *protocol.RelayProxyStatus
	n.prepMu.Lock()
	if prepared := n.prep[topicID]; prepared != nil && prepared.generation == held.Generation {
		relayExpiry = prepared.relayLeafExpiresAt
		relayProxy = prepared.relayProxy
	}
	n.prepMu.Unlock()
	if err := custody.store.Complete(topicID, LastApplied{
		RelayLeafExpiresAt: relayExpiry,
		RelayProxy:         relayProxy,
		OperationID:        held.OperationID,
		Generation:         held.Generation,
		Outcome:            string(protocol.OperationSucceeded),
		Revision:           held.Revision,
		Digest:             digest,
		Cleanup:            held.CleanupResult,
		SandboxStorage:     observation,
		AppliedAt:          time.Now().UTC(),
	}); err != nil {
		n.log().Warn("could not complete a lifecycle command",
			"topic", topicID, "operation", held.OperationID, "error", err)
		return
	}

	n.forgetLifecyclePhase(custody, topicID)
	n.announceLifecycle(custody, topicID, held, protocol.LifecycleProgressReport{
		Status:             protocol.OperationSucceeded,
		RelayLeafExpiresAt: relayExpiry,
		Profile:            declared,
		Digest:             digest,
		BaseVersion:        baseVersion,
		Cleanup:            held.CleanupResult,
		SandboxStorage:     observation,
	})
	n.forgetLifecycleSeq(custody, held.OperationID)
	n.forgetLifecycleWarnings(custody, topicID)
}

// lifecycleFailed completes the held operation with its failure. `hostEvidence`
// distinguishes the finer categories where it has a cause to read; here there
// is only an operator message, so until preparation failures carry a
// machine-readable cause, infrastructure is the honest coarse answer.
func (n *Node) lifecycleFailed(topicID, message string) {
	n.lifecycleFailedRetaining(topicID, message, "", "")
}

// lifecycleFailedRetaining completes a failed restart with the usable
// environment the manager can still prove. Operation-bound callers pass captured
// custody; unbound preparation failures use lifecycleFailed above.
func (n *Node) lifecycleFailedRetaining(topicID, message string, retained protocol.LifecycleState, operationID string) {
	// Its last entry is where the work died, which the failure report carries
	// so the dialog can place the failed step. Keep it until terminal custody is
	// durable, so a failed Complete does not erase locally recoverable state.
	var lastPhase string
	if custody := n.lifecycle; custody != nil {
		custody.mu.Lock()
		lastPhase = custody.phase[topicID]
		custody.mu.Unlock()
	}
	custody, held := n.heldOperation(topicID)
	if held == nil {
		return
	}
	// An operation failure is bound to its captured custody, including after its
	// runtime metadata has been restored from the surviving earlier boot.
	if operationID != "" && held.OperationID != operationID {
		return
	}

	if err := custody.store.Complete(topicID, LastApplied{
		OperationID: held.OperationID,
		Generation:  held.Generation,
		Outcome:     string(protocol.OperationFailed),
		Revision:    held.Revision,
		Retained:    string(retained),
		AppliedAt:   time.Now().UTC(),
	}); err != nil {
		n.log().Warn("could not complete a lifecycle command",
			"topic", topicID, "operation", held.OperationID, "error", err)
		return
	}

	n.forgetLifecyclePhase(custody, topicID)
	failedAt := time.Now().UTC()
	n.announceLifecycle(custody, topicID, held, protocol.LifecycleProgressReport{
		Status:   protocol.OperationFailed,
		Phase:    lastPhase,
		Retained: retained,
		Failure: &protocol.LifecycleFailure{
			Category: protocol.FailureInfrastructure,
			Code:     "preparation_failed",
			Message:  message,
			// Inside the failure too, not just on the report: the failure is
			// the durable record SBX-07.7 reads — a failing step names its
			// phase — and it outlives the operation row's own phase across
			// the Overview's failure rendering.
			Phase:      lastPhase,
			At:         failedAt,
			Generation: held.Generation,
		},
	})
	n.forgetLifecycleSeq(custody, held.OperationID)
	n.forgetLifecycleWarnings(custody, topicID)
}

// lifecycleIdleStopped reports the terminal custody captured when the idle
// sweep claimed the ready environment, before Archive or a later reset could
// change which operation the store calls latest.
func (n *Node) lifecycleIdleStopped(topicID, observedOperationID string, generation uint64) {
	custody := n.lifecycle
	if custody == nil || custody.announceIdle == nil || observedOperationID == "" {
		return
	}

	custody.mu.Lock()
	custody.idleSeq[topicID]++
	seq := custody.idleSeq[topicID]
	custody.mu.Unlock()
	custody.announceIdle(protocol.LifecycleIdleStopReport{
		TopicID: topicID, Daemon: n.InstanceID(), Seq: seq,
		Generation: generation, ObservedOperationID: observedOperationID,
	})
}

// heldOperation is the command custody currently holds for a topic, or nil
// when there is nothing to report against — no custody wired, no command
// delivered, or the command already finished.
func (n *Node) heldOperation(topicID string) (*lifecycleCustody, *Acceptance) {
	custody := n.lifecycle
	if custody == nil {
		return nil, nil
	}
	record, _, err := custody.store.Read(topicID)
	if err != nil {
		n.log().Warn("could not read a topic's lifecycle custody", "topic", topicID, "error", err)

		return nil, nil
	}
	if record.Current == nil {
		return nil, nil
	}
	if record.Current.Daemon != n.InstanceID() {
		// A previous instance's command. This daemon never resumes it — the
		// preparation running now is new work, and completing an interrupted
		// operation from it would forge evidence. Reconnect reconciliation is
		// what answers for the old daemon's custody.
		return nil, nil
	}

	return custody, record.Current
}

func (n *Node) announceLifecycle(
	custody *lifecycleCustody, topicID string, held *Acceptance,
	report protocol.LifecycleProgressReport,
) {
	if custody.announce == nil {
		return
	}

	custody.mu.Lock()
	custody.seq[held.OperationID]++
	seq := custody.seq[held.OperationID]
	report.Warnings = custody.warnings[topicID]
	custody.mu.Unlock()

	report.TopicID = topicID
	n.prepMu.Lock()
	if prepared := n.prep[topicID]; prepared != nil && prepared.generation == held.Generation {
		report.RelayProxy = prepared.relayProxy
	}
	n.prepMu.Unlock()
	report.OperationID = held.OperationID
	report.Generation = held.Generation
	report.Daemon = n.InstanceID()
	report.Seq = seq
	if report.Failure != nil {
		report.Failure.ReportSeq = seq
	}
	custody.announce(report)
}

func (n *Node) forgetLifecyclePhase(custody *lifecycleCustody, topicID string) {
	custody.mu.Lock()
	delete(custody.phase, topicID)
	custody.mu.Unlock()
}

// warnLifecycle replaces what the topic's operation in flight is proceeding
// despite. The node recomputes the whole set from the project's config every
// time it reads it, so this is a replacement and never an append: a warning
// the operator has since fixed has to stop being reported.
//
// It carries names, never values. The report it rides on is the one the hub
// already persists, so this adds no channel.
func (n *Node) warnLifecycle(topicID string, warnings []string) {
	custody := n.lifecycle
	if custody == nil {
		return
	}
	custody.mu.Lock()
	if len(warnings) == 0 {
		delete(custody.warnings, topicID)
	} else {
		custody.warnings[topicID] = warnings
	}
	custody.mu.Unlock()
}

// forgetLifecycleSeq drops a finished operation's sequence counter — nothing
// reports against a completed operation again from this daemon.
func (n *Node) forgetLifecycleSeq(custody *lifecycleCustody, operationID string) {
	custody.mu.Lock()
	delete(custody.seq, operationID)
	custody.mu.Unlock()
}

// forgetLifecycleWarnings ends the set with the operation that computed it,
// after that operation's terminal report has carried it.
//
// Not with the phase, which is forgotten before the terminal report is built:
// the warnings have to still be there for it. And not left to the next
// operation to overwrite, because an operation that fails before it reads the
// project's config — a host clone that will not fetch — never reaches the
// point where they are recomputed, and would report the last one's, including
// after the operator had fixed exactly what they named.
func (n *Node) forgetLifecycleWarnings(custody *lifecycleCustody, topicID string) {
	custody.mu.Lock()
	delete(custody.warnings, topicID)
	custody.mu.Unlock()
}

// LifecycleInventory answers the hub's reconnect question: for each topic the
// hub named, what this machine can prove. Non-destructive by design — nothing
// here creates, ensures or deletes anything — and a topic whose work is in
// flight under this very daemon is skipped, because progress reports own it.
func (n *Node) LifecycleInventory(ctx context.Context, query protocol.LifecycleQuery) protocol.LifecycleInventory {
	inventory := protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{}}
	if n.lifecycle == nil {
		// A node a unit test builds without custody has no sequences to issue
		// and nothing durable to answer from.
		return inventory
	}
	for _, topic := range query.Topics {
		report, include := n.lifecycleEvidence(ctx, topic)
		if include {
			inventory.Reports = append(inventory.Reports, report)
		}
	}

	return inventory
}

// lifecycleEvidence derives one topic's snapshot: the custody the node holds
// (a finished operation's evidence, or process_lost for one a dead daemon
// left running) and what the environment itself proves.
func (n *Node) lifecycleEvidence(ctx context.Context, topic protocol.LifecycleTopicQuery) (protocol.LifecycleReconcileReport, bool) {
	report := protocol.LifecycleReconcileReport{
		TopicID: topic.TopicID,
		Daemon:  n.InstanceID(),
	}

	var custodied bool
	var interruptedRelay bool
	var legacyBootOperationID string
	if custody := n.lifecycle; custody != nil {
		custody.mu.Lock()
		record, found, err := custody.store.Read(topic.TopicID)
		custody.mu.Unlock()
		if err != nil {
			n.log().Warn("could not read a topic's lifecycle custody for reconciliation",
				"topic", topic.TopicID, "error", err)

			return protocol.LifecycleReconcileReport{}, false
		}
		custodied = found && (record.Current != nil || record.LastApplied != nil)
		if applied := record.LastApplied; applied != nil {
			// Older disks have no runtime receipt. Only successful boot custody
			// (including its identity retained by relay maintenance) can bind a
			// supplied Applied snapshot; failed boot custody proves no binding.
			if boot, err := appliedBootOperation(applied, topic.Generation); err == nil {
				legacyBootOperationID = boot
			}
		}

		if current := record.Current; current != nil {
			interruptedRelay = current.Kind == string(protocol.OperationRearmRelay)
			if current.Daemon == n.InstanceID() && current.Status == AcceptanceRunning {
				// This daemon is running it right now; the snapshot has
				// nothing truer to say than the progress reports do.
				return protocol.LifecycleReconcileReport{}, false
			}
			// Accepted or running under a daemon that is gone, with no
			// last-applied evidence to complete from, or accepted by this
			// daemon but never advanced to running: the process is lost.
			report.OperationID = current.OperationID
			report.Generation = current.Generation
			report.Outcome = protocol.OperationFailed
			report.Failure = &protocol.LifecycleFailure{
				Category:   protocol.FailureInfrastructure,
				Code:       "process_lost",
				Message:    "operation was interrupted or never started; no final result was recorded",
				At:         time.Now().UTC(),
				Generation: current.Generation,
			}
		} else if applied := record.LastApplied; applied != nil {
			report.OperationID = applied.OperationID
			report.Generation = applied.Generation
			report.Outcome = protocol.OperationStatus(applied.Outcome)
			report.Retained = protocol.LifecycleState(applied.Retained)
			report.Digest = applied.Digest
			report.Cleanup = applied.Cleanup
			report.SandboxStorage = applied.SandboxStorage
			report.RelayLeafExpiresAt = applied.RelayLeafExpiresAt
			report.RelayProxy = applied.RelayProxy
		}
	}

	evidence, settled := n.sandboxEvidence(topic.TopicID, custodied)
	if !settled {
		// A build, restore or reset is mid-flight: the environment is not
		// settled, and judging it now would call honest work contradictory.
		// This withholds a dead daemon's process_lost answer too — a
		// deliberate deferral to the next reconnect, accepted because the
		// only way to carry it safely would be an environment judgment
		// this moment cannot make, and command-driven execution has since
		// removed the unbound-work case that gets here at all.
		return protocol.LifecycleReconcileReport{}, false
	}
	report.Evidence = evidence
	// A process_lost failure already explains the report and is kept. The
	// hub fails ready or stopped on None evidence anyway; this names the
	// sandbox in that failure, and drops the observation of disks that are
	// not here, which the hub would otherwise refuse the whole report over.
	if evidence == protocol.LifecycleEvidenceNone && custodied && report.Failure == nil {
		if missing := n.missingEnvironment(ctx, topic.TopicID, topic.Generation); missing != nil {
			// Nothing the last operation recorded stands: not the disks it
			// observed, the state it retained, its cleanup proof, digest or
			// relay proxy status. A hub still waiting on that operation
			// completes it as this failure, and one that is not restores
			// nothing from it.
			report.SandboxStorage = nil
			report.Outcome = protocol.OperationFailed
			report.Retained = ""
			report.Cleanup = nil
			report.Digest = ""
			report.RelayProxy = nil
			report.Failure = missing
		}
	}
	// A lost proxy-maintenance process does not invalidate a surviving VM.
	if interruptedRelay && (evidence == protocol.LifecycleEvidenceReady || evidence == protocol.LifecycleEvidenceStopped) {
		report.Retained = protocol.LifecycleState(evidence)
	}
	// Runtime inventory has no host paths or config. Reconnect fills only
	// missing facts on the matching, settled preparation. A nil stamp says
	// the hub found drift; it cannot erase a VM's prepared snapshot.
	n.prepMu.Lock()
	if p := n.prep[topic.TopicID]; p != nil && p.generation == topic.Generation && (p.status == prepReady || p.status == prepArchived) {
		if p.checkout == "" {
			p.checkout = topic.Dir
		}
		// A pending boot's stamp belongs only to that successful boot, not
		// to the prior VM surviving an undelivered or failed restart.
		bootProven := topic.ExpectedBootOperationID == "" ||
			(report.OperationID == topic.ExpectedBootOperationID && report.Outcome == protocol.OperationSucceeded && report.Evidence == protocol.LifecycleEvidenceReady)
		if receipt := p.bootReceipt; receipt != nil {
			// Caller validation: resource generation survives Restart, so a
			// recovered stamp must match this proven boot's declaration. A
			// failed/pending replacement cannot borrow an earlier disk mark.
			bootProven = receipt.Proven && topic.EffectiveSandboxConfig != nil &&
				receipt.RuntimeHash == topic.EffectiveSandboxConfig.RuntimeConfigHash &&
				(topic.ExpectedBootOperationID == "" || topic.ExpectedBootOperationID == receipt.OperationID)
		} else if legacyBootOperationID != "" {
			// Caller validation: without a receipt's declaration hash, hubd
			// must name the successful boot that owns its Applied snapshot.
			bootProven = topic.ExpectedBootOperationID == legacyBootOperationID
		}
		if p.runtimeUnproven {
			bootProven = false // An interrupted boot's disk mark does not identify its runtime.
		}
		if p.effective == nil && topic.EffectiveSandboxConfig != nil && bootProven {
			p.effective = topic.EffectiveSandboxConfig
			p.project = topic.Project
			p.repositorySource = topic.Source
		}
	}
	n.prepMu.Unlock()

	if topic.InspectRelayProxy {
		status := protocol.RelayProxyStatus{}
		manager, _, _, _, _, _, _ := n.sandboxManager()
		if manager != nil {
			if shell, ok := manager.GuestRootShell(topic.TopicID, topic.Generation); ok {
				observed, err := vm.GuestRelayStatus(ctx, shell)
				status = observed
				if err != nil {
					status.Error = err.Error()
				}
			}
		}
		report.RelayProxy = &status
		n.prepMu.Lock()
		if prepared := n.prep[topic.TopicID]; prepared != nil && prepared.generation == topic.Generation {
			prepared.relayProxy = &status
		}
		n.prepMu.Unlock()
	}
	report.Seq = n.lifecycle.nextReconcileSeq(topic.TopicID)

	return report, true
}

// sandboxEvidence is what the machine proves about a sandboxed topic. The
// prep map is the restored truth — ReconcileSandboxes rebuilt it at startup
// from the runtime's own inventory and the prepared marks — so reading it is
// reading what is actually here. Resources without custody are legacy: they
// prove some preparation once finished and nothing else.
func (n *Node) sandboxEvidence(topicID string, custodied bool) (protocol.LifecycleEvidence, bool) {
	preparation, found := n.TopicPreparation(topicID)
	if !found {
		return protocol.LifecycleEvidenceNone, true
	}

	var evidence protocol.LifecycleEvidence
	switch preparation.Status {
	case "ready":
		evidence = protocol.LifecycleEvidenceReady
	case "archived":
		evidence = protocol.LifecycleEvidenceStopped
	case "failed":
		// Named resources that prove neither usable form.
		evidence = protocol.LifecycleEvidenceContradictory
	default:
		// Preparing: unsettled, not judged.
		return "", false
	}
	if !custodied {
		return protocol.LifecycleEvidenceLegacy, true
	}

	return evidence, true
}

// missingEnvironment is the failure for a sandboxed topic this node finished
// building whose runtime home holds neither its VM nor its snapshot — a node
// moved to a new data root, or a runtime home removed under it — or nil when
// the runtime holds either, cannot be asked, or the topic was never built.
// The prepared mark lives in the node's state directory, not the runtime
// home, so it outlives the move and tells a lost environment from one whose
// first preparation failed before a VM existed.
func (n *Node) missingEnvironment(ctx context.Context, topicID string, generation uint64) *protocol.LifecycleFailure {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		// No runtime on this node: it cannot say what a runtime home holds.
		return nil
	}
	prepared := n.preparedMarks()
	if prepared == nil {
		// No marks wired: nothing tells a lost environment from a never-built one.
		return nil
	}
	built, err := prepared.Prepared(protocol.TopicResourceIdentity(topicID, generation))
	if err != nil {
		n.log().Warn("could not read whether a topic's sandbox was built",
			"topic", topicID, "generation", generation, "error", err)
		return nil
	}
	if !built {
		return nil
	}
	state, err := manager.State(ctx, topicID, generation)
	if err != nil {
		// Unknown is not absent: the hub keeps its own judgement.
		n.log().Warn("could not tell whether the runtime home holds a topic's sandbox",
			"topic", topicID, "generation", generation, "error", err)
		return nil
	}
	if state != vm.StateAbsent {
		return nil
	}
	return &protocol.LifecycleFailure{
		Category:   protocol.FailurePlacement,
		Code:       "environment_missing",
		Message:    vm.MissingEnvironment(topicID, generation).Error(),
		At:         time.Now().UTC(),
		Generation: generation,
	}
}

// hostEvidence is what the machine proves about a project's host checkout
// before a sandbox reads or fetches it: the expected checkout exists where the
// hub says it lives and belongs to the project. Nothing is cloned or repaired
// here.
func hostEvidence(ctx context.Context, topic protocol.LifecycleTopicQuery) (protocol.LifecycleEvidence, *protocol.LifecycleFailure, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, fmt.Errorf("inspect project checkout: %w", err)
	}
	if topic.Dir == "" {
		return protocol.LifecycleEvidenceNone, nil, nil
	}
	info, err := os.Stat(topic.Dir)
	if errors.Is(err, os.ErrNotExist) {
		// Only confirmed absence can invalidate an established environment.
		return protocol.LifecycleEvidenceNone, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("inspect project checkout directory: %w", err)
	}
	if !info.IsDir() {
		return protocol.LifecycleEvidenceNone, nil, nil
	}
	// Use the caller's lifetime and do not spend it reading an unused branch.
	root, err := hostCheckoutGit(ctx, topic.Dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, fmt.Errorf("read project checkout root: %w", err)
	}
	var remote string
	if root != "" {
		remote, err = hostCheckoutGit(ctx, topic.Dir, "remote", "get-url", "origin")
		if err != nil {
			return "", nil, fmt.Errorf("read project checkout origin: %w", err)
		}
	}
	actualRepo, found := projects.RepoOf(remote)
	if root == "" || remote == "" || topic.Source == nil && !found {
		return protocol.LifecycleEvidenceContradictory, &protocol.LifecycleFailure{
			Category: protocol.FailureConfiguration,
			Code:     "checkout_repository_missing",
			Message:  fmt.Sprintf("the project checkout at %s has no origin repository; expected %s", topic.Dir, topic.Repo),
			At:       time.Now().UTC(),
		}, nil
	}
	if topic.Source == nil && !topic.Project.SameNamespace(actualRepo) {
		return protocol.LifecycleEvidenceContradictory, &protocol.LifecycleFailure{
			Category: protocol.FailureConfiguration,
			Code:     "checkout_repository_mismatch",
			Message:  fmt.Sprintf("the project checkout at %s belongs to %s, not %s", topic.Dir, actualRepo, topic.Repo),
			At:       time.Now().UTC(),
		}, nil
	}
	// A provider-bound topic must match its approved endpoint as well as its
	// namespace. Do not expose credential-bearing remote URLs in diagnostics.
	if topic.Source != nil && !topic.Source.MatchesProjectRemote(topic.Project, remote) {
		return protocol.LifecycleEvidenceContradictory, &protocol.LifecycleFailure{
			Category: protocol.FailureConfiguration,
			Code:     "checkout_endpoint_mismatch",
			Message:  fmt.Sprintf("the project checkout at %s has an origin outside the provider's approved repository endpoints", topic.Dir),
			At:       time.Now().UTC(),
		}, nil
	}

	return protocol.LifecycleEvidenceReady, nil, nil
}

// Empty output with no error means Git proved the queried repository or origin
// absent. Other failures retain their command error, never credential-bearing
// stderr. Cancellation takes precedence over any process exit classification.
func hostCheckoutGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	// Repository discovery has no distinct missing-repository exit status. Its
	// precise diagnostics must not depend on the node's display language.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("git: %w", ctx.Err())
	}
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		// git-remote's documented missing-remote status; get_url in
		// https://github.com/git/git/blob/v2.55.0/builtin/remote.c exits here
		// only when origin is not configured. Config/usage errors differ.
		const missingRemoteExit = 2
		if args[0] == "remote" && failed.ExitCode() == missingRemoteExit {
			return "", nil
		}
		// setup_git_directory_gently in Git's setup.c emits these exact C-locale
		// diagnostics for discovery reaching its ceiling or filesystem boundary.
		// https://github.com/git/git/blob/v2.55.0/setup.c
		// Discovery also ignores some unreadable metadata. Its diagnostic alone
		// cannot prove absence; existing entries or failed filesystem reads keep
		// the original Git error unknown.
		const fatalExit = 128
		const noRepository = "fatal: not a git repository (or any of the parent directories): .git\n"
		const mountPrefix = "fatal: not a git repository (or any parent up to mount point "
		const mountSuffix = ")\nStopping at filesystem boundary (GIT_DISCOVERY_ACROSS_FILESYSTEM not set).\n"
		message := string(failed.Stderr)
		if failed.ExitCode() == fatalExit && (message == noRepository ||
			strings.HasPrefix(message, mountPrefix) && strings.HasSuffix(message, mountSuffix)) {
			absent, statErr := hostCheckoutMetadataAbsent(ctx, dir)
			if statErr != nil {
				return "", statErr
			}
			if absent {
				return "", nil
			}
		}
	}
	if err != nil {
		return "", fmt.Errorf("git: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Corroborate absence only: never read, validate or interpret Git metadata. A
// directory inside a checkout has no local .git, so check its physical ancestors
// too. A .git file (linked worktree), directory or symlink, or a possible bare
// repository's HEAD, makes Git's failed discovery inconclusive. Checking beyond
// Git's ceilings or mount boundaries is deliberately conservative, not discovery.
func hostCheckoutMetadataAbsent(ctx context.Context, dir string) (bool, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return false, fmt.Errorf("resolve project checkout directory: %w", err)
	}
	physical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return false, fmt.Errorf("resolve project checkout directory: %w", err)
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("inspect project checkout metadata: %w", err)
		}
		for _, name := range []string{".git", "HEAD"} {
			_, err := os.Lstat(filepath.Join(physical, name))
			if err == nil {
				return false, nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return false, fmt.Errorf("inspect project checkout metadata: %w", err)
			}
		}
		parent := filepath.Dir(physical)
		if parent == physical {
			return true, nil
		}
		physical = parent
	}
}

// nextReconcileSeq is the per-topic snapshot sequence, this daemon's own: a
// fresh daemon starts a fresh sequence, and the hub orders per daemon.
func (c *lifecycleCustody) nextReconcileSeq(topicID string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reconcileSeq[topicID]++

	return c.reconcileSeq[topicID]
}
