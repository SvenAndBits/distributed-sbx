package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

var ErrSandboxStorage = errors.New("invalid sandbox storage request")

func deferredSandboxCleanup(ctx context.Context, q querier, topicID string) (protocol.TopicResources, error) {
	var encoded string
	if err := q.QueryRowContext(ctx, `SELECT deferred_cleanup_json FROM topic_sandbox_storage WHERE topic_id=?`, topicID).Scan(&encoded); err != nil {
		return protocol.TopicResources{}, fmt.Errorf("read deferred cleanup: %w", err)
	}
	var resources protocol.TopicResources
	if err := json.Unmarshal([]byte(encoded), &resources); err != nil {
		return resources, fmt.Errorf("decode deferred cleanup: %w", err)
	}
	return resources, nil
}

// Superseding maintenance must not forget exact custody from interrupted recreate.
func deferSandboxCleanup(ctx context.Context, tx *sql.Tx, topicID string, resources protocol.TopicResources) error {
	previous, err := deferredSandboxCleanup(ctx, tx, topicID)
	if err != nil {
		return err
	}
	mergeTopicResources(&previous, resources)
	encoded, err := json.Marshal(previous)
	if err != nil {
		return fmt.Errorf("encode deferred cleanup: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET deferred_cleanup_json=? WHERE topic_id=?`, string(encoded), topicID); err != nil {
		return fmt.Errorf("defer sandbox cleanup: %w", err)
	}
	return nil
}

func completeDockerPurge(ctx context.Context, tx *sql.Tx, topicID string, at time.Time) error {
	// Only validated terminal cleanup proof authorizes fresh retained storage.
	if _, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET volume_incarnation=volume_incarnation+1,volume_provisioned=0,purged_at=? WHERE topic_id=?`, Stamp(at), topicID); err != nil {
		return fmt.Errorf("record Docker purge: %w", err)
	}
	return nil
}

const (
	storageMiB       = int64(1 << 20)
	maxStorageBytes  = int64(1 << 50)
	maxDockerReason  = 1 << 10
	storageFreshness = 30 * time.Second
)

func validateStorageCapacities(c protocol.SandboxStorageCapacities) error {
	for _, size := range []int64{c.RootBytes, c.WorkingBytes, c.VolumeBytes} {
		// Caller capacities must fit disk arithmetic and use whole MiB units.
		if size <= 0 || size > maxStorageBytes || size%storageMiB != 0 {
			return fmt.Errorf("%w: capacities must be positive whole MiB, at most 1 PiB", ErrSandboxStorage)
		}
	}
	return nil
}

func (s *Store) SandboxStorageDefaults(ctx context.Context) (protocol.SandboxDockerSettings, error) {
	var settings protocol.SandboxDockerSettings
	err := s.readers.QueryRowContext(ctx, `SELECT enabled,root_bytes,working_bytes,volume_bytes FROM sandbox_storage_defaults WHERE id=1`).Scan(
		&settings.Enabled, &settings.Capacities.RootBytes, &settings.Capacities.WorkingBytes, &settings.Capacities.VolumeBytes,
	)
	if err != nil {
		return settings, fmt.Errorf("read sandbox defaults: %w", err)
	}
	return settings, nil
}

// overrideSandboxDocker applies the create dialog's answer about the managed
// engine to the storage row the insert trigger has just seeded from the
// hub-wide defaults. Nothing to do for a project caller that had no opinion:
// the default stands. Ad-hoc sandboxes default to no Docker regardless of the
// project default.
func overrideSandboxDocker(ctx context.Context, tx *sql.Tx, topic Topic) error {
	enabled := false
	if topic.Docker != nil {
		enabled = *topic.Docker
	} else if topic.ProjectID != 0 {
		// Project topics inherit the hub default; ad-hoc sandboxes default off.
		return nil
	}
	answer, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET enabled=? WHERE topic_id=?`, enabled, topic.ID)
	if err != nil {
		return fmt.Errorf("apply topic %s Docker setting: %w", topic.ID, err)
	}
	// Defends the operator's answer: the row is the insert trigger's, so no
	// row means the choice would be dropped without anyone noticing.
	rows, err := answer.RowsAffected()
	if err != nil {
		return fmt.Errorf("apply topic %s Docker setting: %w", topic.ID, err)
	}
	if rows != 1 {
		return fmt.Errorf("apply topic %s Docker setting: %d storage rows", topic.ID, rows)
	}
	return nil
}

func (s *Store) SetSandboxStorageDefaults(ctx context.Context, settings protocol.SandboxDockerSettings) error {
	if err := validateStorageCapacities(settings.Capacities); err != nil {
		return err
	}
	_, err := s.exec(ctx, "SetSandboxStorageDefaults", `UPDATE sandbox_storage_defaults SET enabled=?,root_bytes=?,working_bytes=?,volume_bytes=? WHERE id=1`,
		settings.Enabled, settings.Capacities.RootBytes, settings.Capacities.WorkingBytes, settings.Capacities.VolumeBytes)
	if err != nil {
		return fmt.Errorf("save sandbox defaults: %w", err)
	}
	return nil
}

func (s *Store) NodeSandboxStorage(ctx context.Context, nodeID string) (protocol.NodeSandboxStorage, error) {
	var settings protocol.NodeSandboxStorage
	err := s.readers.QueryRowContext(ctx, `SELECT sandbox_host_reserve_bytes FROM nodes WHERE id=?`, nodeID).Scan(&settings.HostReserveBytes)
	if err != nil {
		return settings, fmt.Errorf("read node storage reserve: %w", err)
	}
	return settings, nil
}

func (s *Store) SetNodeSandboxStorage(ctx context.Context, nodeID string, settings protocol.NodeSandboxStorage) error {
	// Caller reserve is a nonnegative whole MiB and must fit admission arithmetic.
	if settings.HostReserveBytes < 0 || settings.HostReserveBytes > maxStorageBytes || settings.HostReserveBytes%storageMiB != 0 {
		return fmt.Errorf("%w: reserve must be nonnegative whole MiB, at most 1 PiB", ErrSandboxStorage)
	}
	result, err := s.exec(ctx, "SetNodeSandboxStorage", `UPDATE nodes SET sandbox_host_reserve_bytes=? WHERE id=?`, settings.HostReserveBytes, nodeID)
	if err != nil {
		return fmt.Errorf("save node storage reserve: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("save node storage reserve: %w", err)
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func topicSandboxStorage(ctx context.Context, q querier, topicID string) (protocol.TopicSandboxStorage, error) {
	value := protocol.TopicSandboxStorage{TopicID: topicID, Stale: true}
	var applied, observation string
	var generation, observedGeneration uint64
	err := q.QueryRowContext(ctx, `SELECT s.enabled,s.root_bytes,s.working_bytes,s.volume_bytes,s.volume_incarnation,s.purged_at,
	 s.applied_json,s.observation_json,COALESCE(l.revision,0),COALESCE(l.generation,0),s.observation_generation,s.unclean_shutdown_at
	 FROM topic_sandbox_storage s LEFT JOIN topic_lifecycles l ON l.topic_id=s.topic_id WHERE s.topic_id=?`, topicID).Scan(
		&value.Desired.Enabled, &value.Desired.Capacities.RootBytes, &value.Desired.Capacities.WorkingBytes,
		&value.Desired.Capacities.VolumeBytes, &value.VolumeIncarnation, &value.PurgedAt, &applied, &observation, &value.Revision, &generation, &observedGeneration, &value.UncleanShutdownAt,
	)
	if err != nil {
		return value, fmt.Errorf("read topic sandbox storage: %w", err)
	}
	value.WorkingIdentity = protocol.DockerWorkingResourceIdentity(topicID, generation)
	value.VolumeIdentity = protocol.DockerVolumeResourceIdentity(topicID, value.VolumeIncarnation)
	if applied != "" {
		if err := json.Unmarshal([]byte(applied), &value.Applied); err != nil {
			return value, fmt.Errorf("decode applied sandbox settings: %w", err)
		}
	}
	if observation != "" {
		if err := json.Unmarshal([]byte(observation), &value.Observation); err != nil {
			return value, fmt.Errorf("decode storage observation: %w", err)
		}
		value.Stale = observedGeneration != generation || value.Observation.Volumes.Identity != value.VolumeIdentity
	}
	value.RestartRequired = value.Applied == nil || *value.Applied != value.Desired
	return value, nil
}

// TopicSandboxStorage reads stored facts only; it never contacts or boots a VM.
func (s *Store) TopicSandboxStorage(ctx context.Context, topicID string) (protocol.TopicSandboxStorage, error) {
	value, err := topicSandboxStorage(ctx, s.readers, topicID)
	if err != nil {
		return value, err
	}
	if value.Observation != nil {
		value.Stale = value.Stale || s.now().Sub(value.Observation.At) > storageFreshness
	}
	return value, nil
}

type SandboxStoragePatch struct {
	ExpectedRevision uint64                             `json:"expectedRevision"`
	Enabled          *bool                              `json:"enabled,omitempty"`
	Capacities       *protocol.SandboxStorageCapacities `json:"capacities,omitempty"`
}

// SetTopicSandboxStorage saves desired state only, serialized with lifecycle custody.
func (s *Store) SetTopicSandboxStorage(ctx context.Context, topicID string, patch SandboxStoragePatch) (protocol.TopicSandboxStorage, error) {
	// Caller must supply a setting, rather than spending a revision on null input.
	if patch.Enabled == nil && patch.Capacities == nil {
		return protocol.TopicSandboxStorage{}, fmt.Errorf("%w: specify enabled or capacities", ErrSandboxStorage)
	}
	err := s.write(ctx, "SetTopicSandboxStorage", func(tx *sql.Tx) error {
		row, err := s.lifecycleRow(ctx, tx, topicID)
		if err != nil {
			return err
		}
		value, err := topicSandboxStorage(ctx, tx, topicID)
		if err != nil {
			return err
		}
		if row.Revision != patch.ExpectedRevision {
			return ErrStaleRevision
		}
		if row.Op != nil && (row.Op.Status == lifecycle.StatusAccepted || row.Op.Status == lifecycle.StatusRunning) {
			return lifecycle.ErrActiveOperation
		}
		if patch.Enabled != nil {
			value.Desired.Enabled = *patch.Enabled
		}
		if patch.Capacities != nil {
			if err := validateStorageCapacities(*patch.Capacities); err != nil {
				return err
			}
			old, next := value.Desired.Capacities, *patch.Capacities
			if value.Applied != nil {
				old.RootBytes = max(old.RootBytes, value.Applied.Capacities.RootBytes)
				old.WorkingBytes = max(old.WorkingBytes, value.Applied.Capacities.WorkingBytes)
				old.VolumeBytes = max(old.VolumeBytes, value.Applied.Capacities.VolumeBytes)
			}
			// Caller cannot shrink a saved capacity, including growth not applied yet.
			if next.RootBytes < old.RootBytes || next.WorkingBytes < old.WorkingBytes || next.VolumeBytes < old.VolumeBytes {
				return fmt.Errorf("%w: capacities can only grow", ErrSandboxStorage)
			}
			value.Desired.Capacities = next
		}
		_, err = tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET enabled=?,root_bytes=?,working_bytes=?,volume_bytes=? WHERE topic_id=?`,
			value.Desired.Enabled, value.Desired.Capacities.RootBytes, value.Desired.Capacities.WorkingBytes, value.Desired.Capacities.VolumeBytes, topicID)
		if err != nil {
			return fmt.Errorf("save topic storage: %w", err)
		}
		row.Revision++
		if err := s.updateLifecycle(ctx, tx, topicID, row.Record); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return protocol.TopicSandboxStorage{}, err
	}
	return s.TopicSandboxStorage(ctx, topicID)
}

func pinSandboxStorage(ctx context.Context, tx *sql.Tx, topicID string, op *lifecycle.Operation) error {
	value, err := topicSandboxStorage(ctx, tx, topicID)
	if err != nil {
		return err
	}
	command := protocol.SandboxStorageCommand{
		Settings: value.Desired, WorkingIdentity: protocol.DockerWorkingResourceIdentity(topicID, op.Generation),
		VolumeIdentity: value.VolumeIdentity, VolumeIncarnation: value.VolumeIncarnation,
	}
	if err := tx.QueryRowContext(ctx, `SELECT volume_provisioned FROM topic_sandbox_storage WHERE topic_id=?`, topicID).Scan(&command.VolumeExpected); err != nil {
		return fmt.Errorf("read volume provisioning: %w", err)
	}
	// Maintenance must not apply settings saved for an explicit future restart.
	if lifecycle.StopsSandbox(op.Kind) && value.Applied != nil {
		command.Settings = *value.Applied
	}
	// Detached store rows have no enrolled executor and cannot dispatch. Preserve
	// the initial reserve for those rows; the operator API requires an owned node.
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(n.sandbox_host_reserve_bytes,5368709120)
	 FROM topics t LEFT JOIN nodes n ON n.id=t.node_id WHERE t.id=?`, topicID).Scan(&command.HostReserveBytes); err != nil {
		return fmt.Errorf("pin storage reserve: %w", err)
	}
	encoded, err := json.Marshal(command)
	if err != nil {
		return fmt.Errorf("encode storage command: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE topic_operations SET sandbox_storage_json=? WHERE topic_id=? AND id=?`, string(encoded), topicID, op.ID); err != nil {
		return fmt.Errorf("pin storage command: %w", err)
	}
	return nil
}

func (s *Store) SandboxStorageCommand(ctx context.Context, topicID, operationID string) (*protocol.SandboxStorageCommand, error) {
	var encoded string
	if err := s.readers.QueryRowContext(ctx, `SELECT sandbox_storage_json FROM topic_operations WHERE topic_id=? AND id=?`, topicID, operationID).Scan(&encoded); err != nil {
		return nil, fmt.Errorf("read pinned storage command: %w", err)
	}
	if encoded == "" {
		return nil, nil
	}
	var command protocol.SandboxStorageCommand
	if err := json.Unmarshal([]byte(encoded), &command); err != nil {
		return nil, fmt.Errorf("decode pinned storage command: %w", err)
	}
	return &command, nil
}

// LifecycleCommandImageTag is the sandbox image version pinned to one
// operation when it was accepted. An operation redelivered after the topic's
// pin moved still boots the version it was created for, which is why the tag
// is copied here rather than read off the topic row at dispatch.
func (s *Store) LifecycleCommandImageTag(ctx context.Context, topicID, operationID string) (string, error) {
	var tag string
	if err := s.readers.QueryRowContext(
		ctx, `SELECT image_tag FROM topic_operations WHERE topic_id=? AND id=?`, topicID, operationID,
	).Scan(&tag); err != nil {
		return "", fmt.Errorf("read pinned image version: %w", err)
	}

	return tag, nil
}

func (s *Store) LifecycleCommandRevision(ctx context.Context, topicID, operationID string) (uint64, error) {
	var revision uint64
	if err := s.readers.QueryRowContext(ctx, `SELECT command_revision FROM topic_operations WHERE topic_id=? AND id=?`, topicID, operationID).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read command revision: %w", err)
	}
	return revision, nil
}

func validateStorageObservation(topicID string, generation, incarnation uint64, observation protocol.SandboxStorageObservation) error {
	if observation.At.IsZero() {
		return fmt.Errorf("%w: storage observation needs a timestamp", ErrSandboxStorage)
	}
	for _, disk := range []protocol.SandboxDiskObservation{observation.Root, observation.Working, observation.Volumes} {
		for _, size := range []*int64{disk.CapacityBytes, disk.GuestUsedBytes, disk.HostAllocatedBytes, disk.ReclaimableBytes} {
			if size != nil && (*size < 0 || *size > maxStorageBytes) {
				return fmt.Errorf("%w: invalid disk measurement", ErrSandboxStorage)
			}
		}
	}
	// Node reports may only describe this topic's currently owned disks.
	if observation.Working.Identity != protocol.DockerWorkingResourceIdentity(topicID, generation) || observation.Volumes.Identity != protocol.DockerVolumeResourceIdentity(topicID, incarnation) {
		return fmt.Errorf("%w: storage identity is not current", lifecycle.ErrStaleReport)
	}
	if docker := observation.Docker; docker != nil {
		if err := validateStorageCapacities(docker.Applied.Capacities); err != nil {
			return err
		}
		if docker.At.IsZero() || len(docker.Reason) > maxDockerReason {
			return fmt.Errorf("%w: Docker timestamp missing or reason exceeds 1 KiB", ErrSandboxStorage)
		}
		switch docker.Health {
		case "ready", "off", "preparing", "failed", "stopped", "unknown":
		default:
			return fmt.Errorf("%w: unknown Docker health", ErrSandboxStorage)
		}
	}
	return nil
}

func persistStorageObservation(ctx context.Context, tx *sql.Tx, topicID string, generation uint64, observation *protocol.SandboxStorageObservation) error {
	if observation == nil {
		return nil
	}
	value, err := topicSandboxStorage(ctx, tx, topicID)
	if err != nil {
		return err
	}
	if err := validateStorageObservation(topicID, generation, value.VolumeIncarnation, *observation); err != nil {
		return err
	}
	// Node's delayed samples cannot replace newer durable measurements.
	if value.Observation != nil && observation.At.Before(value.Observation.At) {
		return lifecycle.ErrStaleReport
	}
	encoded, err := json.Marshal(observation)
	if err != nil {
		return fmt.Errorf("encode storage observation: %w", err)
	}
	applied := ""
	if observation.Docker != nil {
		data, err := json.Marshal(observation.Docker.Applied)
		if err != nil {
			return fmt.Errorf("encode applied Docker settings: %w", err)
		}
		applied = string(data)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET observation_json=?,observation_generation=?,applied_json=CASE WHEN ?='' THEN applied_json ELSE ? END WHERE topic_id=?`, string(encoded), generation, applied, applied, topicID); err != nil {
		return fmt.Errorf("persist storage observation: %w", err)
	}
	if observation.UncleanShutdown {
		if _, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET unclean_shutdown_at=? WHERE topic_id=?`, Stamp(observation.At), topicID); err != nil {
			return fmt.Errorf("record unclean shutdown: %w", err)
		}
	}
	// A measured capacity is the node saying the current volume store exists on
	// disk. From here on its absence is data loss, never a first boot.
	if observation.Volumes.CapacityBytes != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET volume_provisioned=1 WHERE topic_id=?`, topicID); err != nil {
			return fmt.Errorf("record volume provisioning: %w", err)
		}
	}
	return nil
}

// ApplySandboxStorageReport fences periodic observations independently of operation progress.
func (s *Store) ApplySandboxStorageReport(ctx context.Context, nodeID, currentDaemon string, report protocol.SandboxStorageReport) error {
	return s.write(ctx, "ApplySandboxStorageReport", func(tx *sql.Tx) error {
		var owner, daemon, operation string
		var seq, generation uint64
		if err := tx.QueryRowContext(ctx, `SELECT t.node_id,s.observation_daemon,s.observation_seq,s.observation_operation,s.observation_generation FROM topic_sandbox_storage s JOIN topics t ON t.id=s.topic_id WHERE s.topic_id=?`, report.TopicID).Scan(&owner, &daemon, &seq, &operation, &generation); err != nil {
			return fmt.Errorf("read storage report ownership: %w", err)
		}
		row, err := s.lifecycleRow(ctx, tx, report.TopicID)
		if err != nil {
			return err
		}
		// Caller is the owning node's current daemon, observing current lifecycle custody.
		if owner != nodeID || report.Daemon == "" || report.Daemon != currentDaemon || row.Op == nil || row.Op.ID != report.OperationID || row.Generation != report.Generation || report.Seq == 0 {
			return lifecycle.ErrStaleReport
		}
		if daemon == report.Daemon && operation == report.OperationID && generation == report.Generation && report.Seq <= seq {
			return lifecycle.ErrStaleReport
		}
		if err := persistStorageObservation(ctx, tx, report.TopicID, report.Generation, &report.Observation); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET observation_daemon=?,observation_seq=?,observation_operation=?,observation_generation=? WHERE topic_id=?`, report.Daemon, report.Seq, report.OperationID, report.Generation, report.TopicID); err != nil {
			return fmt.Errorf("order storage report: %w", err)
		}
		return nil
	})
}
