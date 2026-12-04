package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// AcceptanceStore is the node's durable memory of lifecycle commands: which
// operation it currently holds for a topic, and which one it last finished.
//
// The hub owns durable orchestration; this store holds only what the node
// needs to answer for itself after a restart — never a second copy of the
// hub's operation record. Two facts per topic, one file: the current command
// acceptance, persisted before the node's 202 and advanced to running before
// any side effect, and the last applied operation with its terminal evidence,
// which replaces the acceptance only once that terminal state is
// reconstructable. Reconnect reconciliation reads both: matching last-applied
// evidence completes an interrupted operation first, whether or not the
// acceptance survives, and an accepted or running record whose execution
// evidence is missing is what the node reports as process_lost.
//
// One file per topic under a node-owned directory, written whole, synced and
// renamed into place, so a crash or power cut leaves the previous record
// rather than half of a new one.
type AcceptanceStore struct {
	Dir string

	// One writer at a time: every method is a read-modify-write of the
	// topic's file, and the supersede in Accept means a concurrent Run or
	// Complete could otherwise silently rebind custody mid-write.
	mu sync.Mutex
}

const acceptanceVersion = 1

// AcceptanceAccepted and AcceptanceRunning are the two statuses the current
// command moves through. There is no terminal status here: finishing replaces
// the acceptance with a LastApplied.
const (
	AcceptanceAccepted = "accepted"
	AcceptanceRunning  = "running"
)

// Acceptance is the one lifecycle command a topic currently holds.
type Acceptance struct {
	OperationID string `json:"operationId"`
	Kind        string `json:"kind"`
	Generation  uint64 `json:"generation"`
	Revision    uint64 `json:"revision,omitempty"`
	// The hub's settings snapshot belongs to this operation, not the project's YAML.
	SandboxStorage *protocol.SandboxStorageCommand `json:"sandboxStorage,omitempty"`
	Source         *protocol.RepositorySource      `json:"source,omitempty"`
	// ProfileHash is the project/profile the command was accepted against, so
	// reconciliation can tell a config that changed underneath an interrupted
	// operation.
	ProfileHash string `json:"profileHash"`
	// Daemon is the daemon instance that accepted it. A different instance
	// finding this record accepted or running knows the process is gone.
	Daemon string `json:"daemon"`
	Status string `json:"status"`
	// Resources are the exact identities this operation intends to create,
	// by cleanup category — the wire's shape, so what the node records is
	// what cleanup is later told to delete.
	Resources protocol.TopicResources `json:"resources"`
	// Cleanup is the Hub's exact older-generation manifest for recreate.
	Cleanup       protocol.TopicResources `json:"cleanup,omitempty"`
	CleanupResult *protocol.CleanupAck    `json:"cleanupResult,omitempty"`
	AcceptedAt    time.Time               `json:"acceptedAt"`
}

// LastApplied is the last operation this node finished for a topic, with the
// terminal evidence reconciliation completes from.
type LastApplied struct {
	// BootOperationID is retained only by relay maintenance, which does not
	// establish a new boot. Ordinary boot completions use OperationID itself.
	BootOperationID string                     `json:"bootOperationId,omitempty"`
	RelayProxy      *protocol.RelayProxyStatus `json:"relayProxy,omitempty"`
	// Public expiry evidence only; the node never persists the leaf or its key.
	RelayLeafExpiresAt string `json:"relayLeafExpiresAt,omitempty"`
	OperationID        string `json:"operationId"`
	Generation         uint64 `json:"generation"`
	Revision           uint64 `json:"revision,omitempty"`
	// Outcome is "succeeded" or "failed".
	Outcome string `json:"outcome"`
	// Retained is a failed restart's evidence of what survived: "ready",
	// "stopped", or empty when nothing usable did.
	Retained string `json:"retained,omitempty"`
	// Digest is the resolved image digest of a successful Sandbox preparation.
	Digest         string                              `json:"digest,omitempty"`
	Cleanup        *protocol.CleanupAck                `json:"cleanup,omitempty"`
	SandboxStorage *protocol.SandboxStorageObservation `json:"sandboxStorage,omitempty"`
	AppliedAt      time.Time                           `json:"appliedAt"`
}

// TopicAcceptance is everything the store holds about one topic.
type TopicAcceptance struct {
	Version int `json:"version"`
	// Activation fences queued suspend commands without advancing environment generation.
	FenceRevision uint64 `json:"fenceRevision,omitempty"`
	// Current is the command in flight, or nil.
	Current *Acceptance `json:"current,omitempty"`
	// LastApplied is the last finished operation, or nil for a topic that has
	// never finished one.
	LastApplied *LastApplied `json:"lastApplied,omitempty"`
	// Deletion is the durable generation fence accepted before cleanup. It
	// remains after resources are gone so delayed lifecycle and terminal commands
	// cannot recreate a deleted topic's work.
	Deletion *DeletionFence `json:"deletion,omitempty"`
}

// DeletionFence is the cleanup operation that owns this topic generation.
type DeletionFence struct {
	OperationID string    `json:"operationId"`
	Generation  uint64    `json:"generation"`
	AcceptedAt  time.Time `json:"acceptedAt"`
}

// ErrCommandHeld refuses a second, different command while one is running:
// node execution is serialized per topic, so the caller finishes or fails the
// held one first. A command still merely accepted is superseded instead — see
// Accept.
var ErrCommandHeld = errors.New("a lifecycle command is already held")

// ErrStaleCleanup refuses a cleanup older than current custody and commands at
// or behind a deletion fence.
var ErrStaleCleanup = errors.New("stale topic generation")

// The same shape the prepared store accepts, checked again here because this
// is a different filesystem namespace and the value becomes a path.
var acceptanceTopicKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func (s *AcceptanceStore) file(topic string) (string, error) {
	if !acceptanceTopicKey.MatchString(topic) {
		return "", fmt.Errorf("%q is not a topic id", topic)
	}
	return filepath.Join(s.Dir, topic+".json"), nil
}

// Accept persists a command before the node answers 202. Idempotent by
// operation id — the hub delivers at least once. A *different* command while
// one is RUNNING under this daemon is refused rather than replaced; one still
// merely accepted is superseded, because by Run's own definition nothing of it
// has been observed to execute — the hub abandons an operation whose start
// never happened, and its next reset must be deliverable rather than wedged
// behind custody nothing will ever complete. A running record left by another
// daemon instance is superseded the same way: that process is gone, nothing
// will ever complete its command, and reconnect reconciliation has already
// reported it process_lost by the time the hub issues the next one.
func (s *AcceptanceStore) Accept(topic string, acceptance Acceptance) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	record, _, err := s.read(topic)
	if err != nil {
		return err
	}
	if record.Deletion != nil && acceptance.Generation <= record.Deletion.Generation {
		return fmt.Errorf("%w: topic %s generation %d was deleted", ErrStaleCleanup, topic, record.Deletion.Generation)
	}
	// Defend reactivation: delayed filing commands cannot stop a newer active topic.
	if acceptance.Revision < record.FenceRevision {
		return fmt.Errorf("%w: operation revision %d is behind activation %d", ErrStaleCleanup, acceptance.Revision, record.FenceRevision)
	}
	// Defend newer execution state, including ordinary restarts within one generation.
	if current := record.Current; current != nil && (acceptance.Generation < current.Generation || acceptance.Revision < current.Revision) {
		return fmt.Errorf("%w: command is behind current execution custody", ErrStaleCleanup)
	}
	if applied := record.LastApplied; applied != nil && (acceptance.Generation < applied.Generation || acceptance.Revision < applied.Revision) {
		return fmt.Errorf("%w: command is behind applied execution custody", ErrStaleCleanup)
	}
	if current := record.Current; current != nil && current.OperationID != acceptance.OperationID &&
		current.Status == AcceptanceRunning && current.Daemon == acceptance.Daemon {
		// Defends this daemon's own executing command: node execution is
		// serialized per topic, and a second command would duplicate side
		// effects. A dead instance's record defends nothing.
		if acceptance.Kind != string(protocol.OperationActivate) || current.Kind != string(protocol.OperationSuspend) || current.Revision >= record.FenceRevision {
			return fmt.Errorf("%w: topic %s holds %s", ErrCommandHeld, topic, current.OperationID)
		}
	}
	if current := record.Current; current != nil && current.OperationID == acceptance.OperationID {
		// Defend operation custody: redelivery cannot change authority or applied settings.
		if !reflect.DeepEqual(current.Cleanup, acceptance.Cleanup) ||
			!reflect.DeepEqual(current.SandboxStorage, acceptance.SandboxStorage) ||
			!reflect.DeepEqual(current.Source, acceptance.Source) ||
			current.Kind != acceptance.Kind || current.Generation != acceptance.Generation ||
			current.Revision != acceptance.Revision {
			return fmt.Errorf("operation %s was redelivered with different custody", acceptance.OperationID)
		}
		// The redelivered command it already holds: keep the record, running
		// status included — re-accepting must not rewind it.
		return nil
	}
	if applied := record.LastApplied; applied != nil && applied.OperationID == acceptance.OperationID {
		// A redelivery of an operation that already finished. Re-accepting it
		// would rewind a completed operation into fresh custody; the answer
		// the hub needs stands on the last-applied evidence instead.
		return nil
	}
	// A maintenance command must preserve an established boot, not invent SSH
	// authority for an unrecorded or failed preparation.
	if acceptance.Kind == string(protocol.OperationRearmRelay) {
		if _, err := appliedBootOperation(record.LastApplied, acceptance.Generation); err != nil {
			return err
		}
	}

	acceptance.Status = AcceptanceAccepted
	record.Current = &acceptance
	return s.write(topic, record)
}

// FenceActivation is durable before cancellation or waiting for the topic lock.
// Accepting the activation itself happens only after the old execution has joined.
func (s *AcceptanceStore) FenceActivation(topic string, generation, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, _, err := s.read(topic)
	if err != nil {
		return err
	}
	// Defend the caller and disk: activation requires ordered custody, never a zero fence.
	if revision == 0 || revision < record.FenceRevision || (record.Deletion != nil && generation <= record.Deletion.Generation) {
		return fmt.Errorf("%w: invalid activation fence", ErrStaleCleanup)
	}
	if current := record.Current; current != nil {
		if generation < current.Generation || revision < current.Revision {
			return fmt.Errorf("%w: activation is behind current custody", ErrStaleCleanup)
		}
		if current.Kind != string(protocol.OperationSuspend) && current.Kind != string(protocol.OperationActivate) {
			return fmt.Errorf("%w: activation cannot interrupt %s", ErrCommandHeld, current.Kind)
		}
	}
	if applied := record.LastApplied; applied != nil && (generation < applied.Generation || revision < applied.Revision) {
		return fmt.Errorf("%w: activation is behind applied generation", ErrStaleCleanup)
	}
	record.FenceRevision = revision
	return s.write(topic, record)
}

// RecordCleanup persists a recreate's exact successful cleanup proof before
// the replacement environment is built, so a daemon restart can bind the
// eventual terminal success to work already completed.
func (s *AcceptanceStore) RecordCleanup(topic, operationID string, proof protocol.CleanupAck) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	record, _, err := s.read(topic)
	if err != nil {
		return err
	}
	if record.Current == nil || record.Current.OperationID != operationID {
		return fmt.Errorf("topic %s does not hold operation %s", topic, operationID)
	}
	if proof.TopicID != topic || proof.OperationID != operationID || proof.Generation != record.Current.Generation {
		return fmt.Errorf("cleanup proof does not match operation %s", operationID)
	}
	record.Current.CleanupResult = &proof
	return s.write(topic, record)
}

// FenceCleanup persists deletion authority before any process or resource is
// stopped. It is idempotent by operation and rejects a generation older than
// the node's current or last-applied lifecycle custody.
func (s *AcceptanceStore) FenceCleanup(topic string, fence DeletionFence) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	record, _, err := s.read(topic)
	if err != nil {
		return err
	}
	latest := uint64(0)
	if record.Current != nil {
		latest = record.Current.Generation
	}
	if record.LastApplied != nil && record.LastApplied.Generation > latest {
		latest = record.LastApplied.Generation
	}
	if record.Deletion != nil {
		if record.Deletion.OperationID == fence.OperationID && record.Deletion.Generation == fence.Generation {
			return nil
		}
		if record.Deletion.Generation > latest {
			latest = record.Deletion.Generation
		}
	}
	if fence.Generation < latest {
		return fmt.Errorf("%w: cleanup generation %d is behind topic generation %d", ErrStaleCleanup, fence.Generation, latest)
	}
	record.Deletion = &fence
	return s.write(topic, record)
}

// Run advances the held command to running before command-driven execution
// performs its first side effect.
func (s *AcceptanceStore) Run(topic, operationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	record, _, err := s.read(topic)
	if err != nil {
		return err
	}
	if record.Current == nil || record.Current.OperationID != operationID {
		return fmt.Errorf("topic %s does not hold operation %s", topic, operationID)
	}
	if record.Current.Status == AcceptanceRunning {
		return nil
	}
	record.Current.Status = AcceptanceRunning
	return s.write(topic, record)
}

// Complete replaces the held command with its terminal evidence, in one
// rename: from this moment the operation's outcome is reconstructable and
// the acceptance is gone.
func (s *AcceptanceStore) Complete(topic string, applied LastApplied) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	record, _, err := s.read(topic)
	if err != nil {
		return err
	}
	if record.Current == nil || record.Current.OperationID != applied.OperationID {
		return fmt.Errorf("topic %s does not hold operation %s", topic, applied.OperationID)
	}
	if record.Current.Kind == string(protocol.OperationRearmRelay) {
		boot, err := appliedBootOperation(record.LastApplied, applied.Generation)
		if err != nil {
			return err
		}
		applied.BootOperationID = boot
	}
	record.Current = nil
	record.LastApplied = &applied
	return s.write(topic, record)
}

func appliedBootOperation(applied *LastApplied, generation uint64) (string, error) {
	// The disk must prove the same generation and a usable boot. A failed
	// relay re-arm can retain it; a failed preparation or restart cannot.
	if applied == nil || applied.Generation != generation {
		return "", errors.New("no recorded boot for this environment generation")
	}
	if applied.BootOperationID != "" && (applied.Outcome == "succeeded" || applied.Retained == "ready") {
		return applied.BootOperationID, nil
	}
	if applied.Outcome == "succeeded" && applied.OperationID != "" {
		return applied.OperationID, nil
	}
	return "", errors.New("the recorded preparation did not establish a usable boot")
}

// Read is everything held for a topic, and whether anything is. A file that
// cannot be read or parsed is an error, not an absence: "no record" and
// "cannot tell" refuse the same things but not with the same message.
func (s *AcceptanceStore) Read(topic string) (TopicAcceptance, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.read(topic)
}

func (s *AcceptanceStore) read(topic string) (TopicAcceptance, bool, error) {
	path, err := s.file(topic)
	if err != nil {
		return TopicAcceptance{}, false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return TopicAcceptance{Version: acceptanceVersion}, false, nil
	}
	if err != nil {
		return TopicAcceptance{}, false, fmt.Errorf("reading the acceptance of topic %s: %w", topic, err)
	}

	var record TopicAcceptance
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil {
		return TopicAcceptance{}, false, fmt.Errorf("reading the acceptance of topic %s: %w", topic, err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected trailing JSON value")
		}
		return TopicAcceptance{}, false, fmt.Errorf("reading the acceptance of topic %s: %w", topic, err)
	}
	if record.Version != acceptanceVersion {
		return TopicAcceptance{}, false, fmt.Errorf(
			"reading the acceptance of topic %s: version %d is not %d", topic, record.Version, acceptanceVersion,
		)
	}
	return record, true, nil
}

// Clear removes everything held for a topic — what cleanup does on its way
// out. Removing nothing is success.
func (s *AcceptanceStore) Clear(topic string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, err := s.file(topic)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clearing the acceptance of topic %s: %w", topic, err)
	}
	return nil
}

func (s *AcceptanceStore) write(topic string, record TopicAcceptance) error {
	path, err := s.file(topic)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", s.Dir, err)
	}
	record.Version = acceptanceVersion
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode the acceptance of topic %s: %w", topic, err)
	}
	data = append(data, '\n')

	// Synced before the rename and the directory synced after it, because the
	// hub is told 202 on the strength of this record: a power cut that ate it
	// would turn at-least-once redelivery into duplicate side effects.
	tmp, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("recording the acceptance of topic %s: %w", topic, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close() //nolint:errcheck // the write error is primary
		return fmt.Errorf("recording the acceptance of topic %s: %w", topic, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close() //nolint:errcheck // the sync error is primary
		return fmt.Errorf("recording the acceptance of topic %s: %w", topic, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("recording the acceptance of topic %s: %w", topic, err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return fmt.Errorf("recording the acceptance of topic %s: %w", topic, err)
	}
	directory, err := os.Open(s.Dir)
	if err != nil {
		return fmt.Errorf("recording the acceptance of topic %s: %w", topic, err)
	}
	defer directory.Close() //nolint:errcheck // Sync reports persistence failures
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("recording the acceptance of topic %s: %w", topic, err)
	}
	return nil
}
