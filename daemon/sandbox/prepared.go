package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// PreparedStore is the node's durable record of which topics finished
// preparation — the one fact a restarted daemon cannot work out for itself.
//
// A topic's VM exists from the first moment of preparation, so its presence
// says nothing about whether the clone landed, the setup commands ran or the
// harness ever started. Nothing in the VM's name, its state or the runtime's
// inventory separates a finished sandbox from one whose preparation was cut
// short by a restart, and a node that guessed "ready" would hand the next
// terminal a half-built machine (SBX-07, SBX-19). So preparation writes a mark
// where it ends, and reconciliation reads it: a topic with a mark comes back
// ready, a topic without it comes back failed and hard reset is the way on.
//
// The mark is about the topic's disk, not about a particular VM. Archiving
// stops the VM and writes that disk to a snapshot, so the mark rides through
// an archive untouched; a rebuild is what clears it, the restore included,
// which clears and rewrites it on its own way through.
//
// So a missing mark means "half-built" only for a topic with no snapshot. A
// topic that has one is a topic whose disk was snapshotted before the work
// that lost the mark began, and reconciliation sends it back to that snapshot
// rather than calling it failed — an archived topic comes back archived, and
// so does a running one whose restore this node did not live to finish.
//
// One file per topic under a node-owned directory, beside the node's other
// state and never inside a checkout. The file also records the exact node-local
// network rules that preparation applied, so removing a rule can remain
// truthful until the running VM is restarted without it.
type PreparedStore struct {
	Dir string
}

const preparedVersion = 1

// Prepared is one successfully applied Sandbox build.
type Prepared struct {
	Version           int       `json:"version"`
	AppliedAt         time.Time `json:"appliedAt"`
	OverlayGeneration uint64    `json:"overlayGeneration"`
	OverlayAllow      []string  `json:"overlayAllow"`
	// Nil identifies installed pre-Fleet marks: their boot has no proven Fleet rules.
	FleetAllow []string `json:"fleetAllow"`
}

// topicKey is the shape of a topic id this store will make a file name of.
// The same shape the VM package's names accept, checked again here because
// this is a different filesystem namespace and the value becomes a path.
var topicKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func (s *PreparedStore) file(topic string) (string, error) {
	if !topicKey.MatchString(topic) {
		return "", fmt.Errorf("%q is not a topic id", topic)
	}
	return filepath.Join(s.Dir, topic), nil
}

// Mark records that this topic's preparation finished and the exact overlay it
// applied. Called where preparation ends and nowhere else.
func (s *PreparedStore) Mark(topic string, generation uint64, allow, fleetAllow []string) (Prepared, error) {
	path, err := s.file(topic)
	if err != nil {
		return Prepared{}, err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return Prepared{}, fmt.Errorf("creating %s: %w", s.Dir, err)
	}
	record := Prepared{
		Version: preparedVersion, AppliedAt: time.Now().UTC(),
		OverlayGeneration: generation, OverlayAllow: slices.Clone(allow),
		FleetAllow: slices.Clone(fleetAllow),
	}
	slices.Sort(record.OverlayAllow)
	slices.Sort(record.FleetAllow)
	data, err := json.Marshal(record)
	if err != nil {
		return Prepared{}, fmt.Errorf("encode prepared topic %s: %w", topic, err)
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return Prepared{}, fmt.Errorf("recording that topic %s is prepared: %w", topic, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return Prepared{}, fmt.Errorf("recording that topic %s is prepared: %w", topic, err)
	}
	// Finished: whatever the fence guarded against is over.
	if err := removeIfPresent(path + fenceSuffix); err != nil {
		return Prepared{}, fmt.Errorf("recording that topic %s is prepared: %w", topic, err)
	}
	return record, nil
}

// fenceSuffix names a topic's fence beside its mark. A topic key cannot
// contain a dot, so no topic's mark is ever another's fence.
const fenceSuffix = ".fence"

// Fence records that this topic is about to boot a VM whose runtime is not yet
// proven: a first preparation's or a restart's replacement. For as long as it
// stands, reconciliation reads the topic as never ready: restored again with a
// mark, failed without one. Mark takes it away, and so do Unfence and Clear.
func (s *PreparedStore) Fence(topic string) error {
	path, err := s.file(topic)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", s.Dir, err)
	}
	if err := os.WriteFile(path+fenceSuffix, nil, 0o600); err != nil {
		return fmt.Errorf("recording that topic %s is being prepared: %w", topic, err)
	}
	return nil
}

// Unfence takes the topic's fence away and leaves its mark as it stands: a
// restart that ended with no unproven replacement running.
func (s *PreparedStore) Unfence(topic string) error {
	path, err := s.file(topic)
	if err != nil {
		return err
	}
	if err := removeIfPresent(path + fenceSuffix); err != nil {
		return fmt.Errorf("clearing the preparation fence of topic %s: %w", topic, err)
	}
	return nil
}

// Fenced answers whether the topic's fence stands.
func (s *PreparedStore) Fenced(topic string) (bool, error) {
	path, err := s.file(topic)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path + fenceSuffix)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the preparation fence of topic %s: %w", topic, err)
	}
	return true, nil
}

// Held answers whether the store holds anything for the topic — a mark or a
// fence — which is what a cleanup has to take away.
func (s *PreparedStore) Held(topic string) (bool, error) {
	_, marked, err := s.Read(topic)
	if err != nil || marked {
		return marked, err
	}
	return s.Fenced(topic)
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	return nil
}

// Clear takes a topic's mark and its fence away: its VM is being rebuilt or
// removed, so what stands on the machine is no longer a finished preparation
// nor one under way. Removing a mark that is not there is success — both
// callers are idempotent.
func (s *PreparedStore) Clear(topic string) error {
	path, err := s.file(topic)
	if err != nil {
		return err
	}
	for _, held := range []string{path, path + fenceSuffix} {
		if err := removeIfPresent(held); err != nil {
			return fmt.Errorf("clearing the prepared mark of topic %s: %w", topic, err)
		}
	}
	return nil
}

// Read answers whether this topic's preparation is recorded as finished and,
// when it is, the network policy that successful build applied.
// A read that fails is an error rather than a false: "no mark" and "cannot
// tell" lead to the same refusal but not to the same message.
func (s *PreparedStore) Read(topic string) (Prepared, bool, error) {
	path, err := s.file(topic)
	if err != nil {
		return Prepared{}, false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Prepared{}, false, nil
	}
	if err != nil {
		return Prepared{}, false, fmt.Errorf("reading the prepared mark of topic %s: %w", topic, err)
	}
	var stored struct {
		Version           int       `json:"version"`
		AppliedAt         time.Time `json:"appliedAt"`
		OverlayGeneration *uint64   `json:"overlayGeneration"`
		OverlayAllow      []string  `json:"overlayAllow"`
		FleetAllow        []string  `json:"fleetAllow"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&stored); err != nil {
		return Prepared{}, false, fmt.Errorf("reading the prepared mark of topic %s: %w", topic, err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected trailing JSON value")
		}
		return Prepared{}, false, fmt.Errorf("reading the prepared mark of topic %s: %w", topic, err)
	}
	if stored.Version != preparedVersion || stored.AppliedAt.IsZero() ||
		stored.OverlayGeneration == nil || stored.OverlayAllow == nil {
		return Prepared{}, false, fmt.Errorf("reading the prepared mark of topic %s: invalid version or applied state", topic)
	}
	record := Prepared{
		Version: stored.Version, AppliedAt: stored.AppliedAt,
		OverlayGeneration: *stored.OverlayGeneration, OverlayAllow: stored.OverlayAllow,
		FleetAllow: stored.FleetAllow,
	}
	return record, true, nil
}

// Prepared answers only whether a valid applied record exists. Callers that
// need its network snapshot use Read.
func (s *PreparedStore) Prepared(topic string) (bool, error) {
	_, found, err := s.Read(topic)
	return found, err
}
