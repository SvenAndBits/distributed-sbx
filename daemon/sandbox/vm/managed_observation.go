//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// preparedObservation describes verified, still-detached Docker disks. Docker
// is nil: nothing has been applied yet, only provisioned.
func preparedObservation(topic string, generation uint64, command protocol.SandboxStorageCommand, measured storage.Observation) protocol.SandboxStorageObservation {
	now := time.Now().UTC()
	observation := protocol.SandboxStorageObservation{At: now}
	observation.Root = protocol.SandboxDiskObservation{Identity: protocol.TopicResourceIdentity(topic, generation), MeasuredAt: &now, Unavailable: "runtime root allocation measurement unavailable"}
	observation.Working = detachedDiskObservation(command.WorkingIdentity, measured.Working, measured.ObservedAt, true)
	observation.WorkingSeed = workingSeedObservation(measured.Working)
	observation.Volumes = detachedDiskObservation(command.VolumeIdentity, measured.Volumes, measured.ObservedAt, false)
	return observation
}

func workingSeedObservation(source *storage.DiskObservation) *protocol.SandboxWorkingSeed {
	// Reclaimed disks and disks created before seed metadata have no outcome.
	if source == nil || source.Artifact.Seed == nil {
		return nil
	}
	seed := source.Artifact.Seed
	return &protocol.SandboxWorkingSeed{GoldenID: seed.GoldenID, Reason: seed.Reason}
}

// detachedDiskObservation reports what the host knows about a disk nobody has
// mounted: its identity, capacity and allocation, never a guest usage.
func detachedDiskObservation(identity string, source *storage.DiskObservation, at time.Time, reclaimable bool) protocol.SandboxDiskObservation {
	now := time.Now().UTC()
	target := protocol.SandboxDiskObservation{Identity: identity, MeasuredAt: &now, Unavailable: "Docker disk not provisioned"}
	if source == nil {
		return target
	}
	if target.Identity == "" {
		target.Identity = source.Artifact.ID
	}
	allocated := source.HostAllocatedBytes
	capacity := source.Artifact.Capacity
	measured := at
	target.CapacityBytes = &capacity
	target.HostAllocatedBytes = &allocated
	target.MeasuredAt = &measured
	target.NeedsRecovery = source.NeedsRecovery
	target.Unavailable = "guest usage unavailable while detached"
	if source.NeedsRecovery {
		target.Unavailable = "guest usage unavailable until the disk is recovered"
	}
	if reclaimable {
		target.ReclaimableBytes = &allocated
	}
	return target
}

// ObserveStorage reads host artifacts and, only when already attached, guest usage.
func (m *Manager) ObserveStorage(ctx context.Context, topic string, generation uint64) (protocol.SandboxStorageObservation, error) {
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return protocol.SandboxStorageObservation{}, err
	}
	defer release()
	now := time.Now().UTC()
	observation := protocol.SandboxStorageObservation{At: now}
	observation.Root = protocol.SandboxDiskObservation{Identity: protocol.TopicResourceIdentity(topic, generation), MeasuredAt: &now, Unavailable: "runtime root allocation measurement unavailable"}
	observation.Working = protocol.SandboxDiskObservation{MeasuredAt: &now, Unavailable: "Docker working disk not provisioned"}
	observation.Volumes = protocol.SandboxDiskObservation{MeasuredAt: &now, Unavailable: "Docker volume disk not provisioned"}
	if m.storage != nil {
		measured, err := m.storage.Observe(ctx, topic)
		if err != nil {
			return observation, fmt.Errorf("observe Docker disks: %w", err)
		}
		observation.Working = detachedDiskObservation("", measured.Working, measured.ObservedAt, true)
		observation.WorkingSeed = workingSeedObservation(measured.Working)
		observation.Volumes = detachedDiskObservation("", measured.Volumes, measured.ObservedAt, false)
	}
	binding, configured := m.binding(topic, generation)
	metadata, err := m.rootMetadata(ctx, topic, generation)
	if err != nil {
		return observation, err
	}
	if metadata != nil {
		binding.command = metadata.Command
		configured = true
		observation.UncleanShutdown = metadata.Unclean
	}
	if configured {
		observation.Root.CapacityBytes = &binding.command.Settings.Capacities.RootBytes
		observation.Working.Identity = binding.command.WorkingIdentity
		observation.Volumes.Identity = binding.command.VolumeIdentity
		if metadata != nil {
			observation.Docker = &protocol.SandboxDockerObservation{At: now, Applied: metadata.Command.Settings, Health: "stopped"}
		}
	}
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		// Nothing is running for this generation. A force stop here killed
		// nothing and has no unclean shutdown to record, which is the fact
		// hubd needs to settle such an operation as a success.
		observation.NothingRunning = true
		root, err := retainedRootObservation(ctx, topic, generation)
		if err != nil {
			return observation, err
		}
		observation.Root = root
		return observation, nil
	}
	for _, pair := range []struct {
		mount  string
		target *protocol.SandboxDiskObservation
	}{
		{"/", &observation.Root}, {DockerWorkingMount, &observation.Working}, {DockerVolumesMount, &observation.Volumes},
	} {
		if pair.mount != "/" && (!configured || !binding.command.Settings.Enabled) {
			continue
		}
		used, err := guestDiskUsage(ctx, sb, pair.mount)
		if err != nil {
			pair.target.Unavailable = err.Error()
			continue
		}
		pair.target.GuestUsedBytes = &used
		if pair.target.HostAllocatedBytes != nil {
			pair.target.Unavailable = ""
		}
	}
	if observation.Docker != nil {
		observation.Docker.Health = "off"
		if binding.command.Settings.Enabled {
			observation.Docker.Health = "ready"
		}
		if _, err := managedReadiness(ctx, sb, binding.command.Settings.Enabled); err != nil {
			observation.Docker.Health = "failed"
			observation.Docker.Reason = DockerHealthReason(err)
		}
	}
	return observation, nil
}
