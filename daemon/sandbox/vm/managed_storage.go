//go:build sandboxvm

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type managedBinding struct {
	command  protocol.SandboxStorageCommand
	token    storage.Token
	revision uint64
}

// UseManagedStorage binds the node's durable disk store before reconciliation.
func (m *Manager) UseManagedStorage(store *storage.Store) { m.storage = store }

// UseGoldenStorage binds the shared project cache before reconciliation or boot.
// The node's golden-check worker and the VM manager must use the same store.
func (m *Manager) UseGoldenStorage(store *golden.Store) { m.golden = store }

// SetStoragePreparedHandler registers the hub acknowledgment a managed boot
// waits for between verifying its Docker disks and exposing them to the guest.
func (m *Manager) SetStoragePreparedHandler(handler func(context.Context, string, uint64, protocol.SandboxStorageObservation) error) {
	m.storagePrepared = handler
}

// ConfigureStorage binds an accepted lifecycle command without provisioning or booting.
func (m *Manager) ConfigureStorage(ctx context.Context, topic string, generation, revision uint64, command protocol.SandboxStorageCommand) error {
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return err
	}
	defer release()
	if err := validateManagedIdentity(topic, generation, command); err != nil {
		return err
	}
	if m.storage == nil {
		return errors.New("managed storage store is not configured")
	}
	observed, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return fmt.Errorf("read managed disk custody: %w", err)
	}
	if revision == 0 || observed.Resources.Token.Operation > revision || observed.Resources.Token.Generation > generation {
		return storage.ErrStale
	}
	m.mu.Lock()
	m.managed[protocol.TopicResourceIdentity(topic, generation)] = managedBinding{command: command, revision: revision, token: observed.Resources.Token}
	m.mu.Unlock()
	return nil
}

func (m *Manager) configureStorage(ctx context.Context, topic string, generation, revision uint64, command protocol.SandboxStorageCommand) error {
	if err := validateManagedIdentity(topic, generation, command); err != nil {
		return err
	}
	if m.storage == nil {
		return errors.New("managed storage store is not configured")
	}
	var previous *storage.Stopped
	observed, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return fmt.Errorf("read managed disk ownership: %w", err)
	}
	old := observed.Resources.Token
	if observed.Resources.Metadata != nil && observed.Resources.Metadata.VolumeIdentity != command.VolumeIdentity && !observed.Resources.Purged {
		return errors.New("accepted command names a different retained volume incarnation")
	}
	// Defend retained data against a lost node store: hubd remembers that this
	// volume store was provisioned, and only an acknowledged purge explains its
	// absence. Anything else is data loss and does not get an empty replacement.
	if command.VolumeExpected && observed.Resources.Volumes == nil && !observed.Resources.Purged {
		return fmt.Errorf("hubd expects the retained Docker volume store %s, but this node's runtime home holds none:"+
			" the volumes are gone. Delete the topic and create it again", command.VolumeIdentity)
	}
	if old.Topic == "" {
		metadata, err := m.rootMetadata(ctx, topic, generation)
		if err != nil {
			return err
		}
		// A root that already ran Docker proves provisioning happened; a lost
		// node manifest must not replace its expected volume store with an empty one.
		if metadata != nil && metadata.Command.Settings.Enabled {
			return errors.New("managed Docker ownership manifest is missing for a provisioned root")
		}
	}
	if old.Topic != "" && (old.Generation != generation || old.Operation != revision) {
		// A persisted reservation is released only after runtime exit and detach,
		// never because this manager's in-memory handle map happens to be empty.
		if err := m.stop(ctx, topic, old.Generation); err != nil {
			return err
		}
		previous = &storage.Stopped{Token: old, Acknowledged: true}
		if err := m.storage.Release(ctx, *previous); err != nil {
			return fmt.Errorf("release prior disk reservation: %w", err)
		}
		if old.Generation != generation {
			if err := m.storage.ReclaimWorking(ctx, *previous); err != nil {
				return fmt.Errorf("reclaim prior working disk: %w", err)
			}
		}
	}
	token, err := m.storage.Claim(ctx, topic, generation, revision, previous)
	if err != nil {
		return fmt.Errorf("claim managed disks: %w", err)
	}
	m.mu.Lock()
	m.managed[protocol.TopicResourceIdentity(topic, generation)] = managedBinding{command: command, token: token, revision: revision}
	m.mu.Unlock()
	return nil
}

func (m *Manager) binding(topic string, generation uint64) (managedBinding, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	binding, ok := m.managed[protocol.TopicResourceIdentity(topic, generation)]
	return binding, ok
}

func (m *Manager) reconcileManagedStorage(ctx context.Context, topic string, generation uint64, archived bool) error {
	metadata, err := m.rootMetadata(ctx, topic, generation)
	if err != nil {
		return err
	}
	if metadata == nil {
		return nil
	}
	if m.storage == nil {
		return errors.New("cannot reconcile managed VM without its disk ownership store")
	}
	observed, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return fmt.Errorf("reconcile disk custody: %w", err)
	}
	// Runtime metadata proves prior ownership even if the node journal was lost.
	if observed.Resources.Token.Topic == "" || observed.Resources.Token.Generation != generation {
		return errors.New("managed VM root does not match persisted disk custody")
	}
	if !archived && metadata.Command.Settings.Enabled && !observed.Resources.Active {
		return errors.New("running Docker VM has no active disk reservation")
	}
	if archived {
		if err := m.stop(ctx, topic, generation); err != nil {
			return err
		}
		if err := m.storage.Release(ctx, storage.Stopped{Token: observed.Resources.Token, Acknowledged: true}); err != nil {
			return fmt.Errorf("release archived reservation: %w", err)
		}
	}
	m.mu.Lock()
	m.managed[protocol.TopicResourceIdentity(topic, generation)] = managedBinding{command: metadata.Command, token: observed.Resources.Token, revision: observed.Resources.Token.Operation}
	m.mu.Unlock()
	return nil
}

func (m *Manager) managedBootOptions(ctx context.Context, topic string, generation, revision uint64, command protocol.SandboxStorageCommand, snapshot string, project protocol.ProjectDescriptor) ([]microsandbox.SandboxOption, error) {
	if err := m.configureStorage(ctx, topic, generation, revision, command); err != nil {
		return nil, err
	}
	binding, _ := m.binding(topic, generation)
	if snapshot != "" {
		if err := m.prepareManagedRoot(ctx, snapshot, command.Settings.Capacities.RootBytes); err != nil {
			return nil, err
		}
	}
	observed, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return nil, err
	}
	if err := m.storage.SetReserve(ctx, command.HostReserveBytes); err != nil {
		return nil, fmt.Errorf("set host storage reserve: %w", err)
	}
	if err := m.storage.CheckAdmission(ctx); err != nil {
		return nil, fmt.Errorf("admit root storage: %w", err)
	}
	if snapshot != "" {
		artifact, err := microsandbox.Snapshot.Open(ctx, snapshot)
		if err != nil {
			return nil, fmt.Errorf("open associated root snapshot: %w", err)
		}
		metadata, err := parseManagedLabels(artifact.Labels())
		if err != nil {
			return nil, err
		}
		// Retained root and volume identity are one association, except after
		// the store durably acknowledged the user's explicit volume purge.
		if metadata == nil || metadata.Command.VolumeIdentity != command.VolumeIdentity && !observed.Resources.Purged {
			return nil, errors.New("retained root belongs to a different or unknown Docker volume store")
		}
	}
	if !command.Settings.Enabled {
		return nil, m.bindStorageMetadata(ctx, binding, topic, generation)
	}
	stopped := storage.Stopped{Token: binding.token, Acknowledged: true}
	// A killed guest leaves an unreplayed ext4 journal behind, so the root's
	// Unclean label is what explains a dirty disk here. The label alone does not
	// trigger repair: only a disk that actually reports NeedsRecovery is
	// recovered, because repair is a full-capacity copy and an unclean stop that
	// left both disks clean has nothing to repair. This point is after a
	// confirmed stop and before anything is attached, which is the only place
	// repair is allowed: RecoverFilesystem repairs a copy and publishes it,
	// leaving the retained bytes untouched until the copy verifies.
	resources := observed.Resources
	for _, disk := range []struct {
		kind storage.Kind
		obs  *storage.DiskObservation
	}{{storage.Working, observed.Working}, {storage.Volumes, observed.Volumes}} {
		if disk.obs == nil || !disk.obs.NeedsRecovery {
			continue
		}
		recovered, err := m.storage.RecoverFilesystem(ctx, stopped, disk.kind)
		if err != nil {
			return nil, fmt.Errorf("recover the %s disk after an unclean stop: %w", disk.kind, err)
		}
		resources = recovered
	}
	for _, disk := range []struct {
		kind     storage.Kind
		artifact *storage.Artifact
		capacity int64
	}{
		{storage.Working, resources.Working, command.Settings.Capacities.WorkingBytes},
		{storage.Volumes, resources.Volumes, command.Settings.Capacities.VolumeBytes},
	} {
		if disk.artifact == nil || disk.artifact.Capacity == disk.capacity {
			continue
		}
		// Capacity is grow-only: shrinking would have to discard bytes the
		// operator kept, so it is refused here rather than in the store, where
		// the error would name a copy nobody asked for.
		if disk.capacity < disk.artifact.Capacity {
			return nil, fmt.Errorf(
				"the %s disk is %d bytes and cannot be shrunk to %d",
				disk.kind, disk.artifact.Capacity, disk.capacity,
			)
		}
		if _, err := m.storage.Grow(ctx, stopped, disk.kind, disk.capacity); err != nil {
			return nil, fmt.Errorf("grow %s disk: %w", disk.kind, err)
		}
	}
	template, closeTemplate := m.workingTemplate(project, resources.Working == nil)
	defer closeTemplate()
	resources, err = m.storage.EnsureFromTemplate(ctx, binding.token, storage.Capacities{Working: command.Settings.Capacities.WorkingBytes, Volumes: command.Settings.Capacities.VolumeBytes}, observed.Resources.Purged, template)
	if err != nil {
		return nil, fmt.Errorf("prepare Docker disks: %w", err)
	}
	if err := m.bindStorageMetadata(ctx, binding, topic, generation); err != nil {
		return nil, err
	}
	// Defend the retained volume store: hubd records that it was provisioned
	// before any workload can write to it, so a later lost node manifest is
	// missing data rather than a first boot. A boot with nobody to tell stays off.
	if m.storagePrepared == nil {
		return nil, errors.New("managed Docker disks need a hub acknowledgment handler before boot")
	}
	prepared, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("observe prepared Docker disks: %w", err)
	}
	if err := m.storagePrepared(ctx, topic, generation, preparedObservation(topic, generation, command, prepared)); err != nil {
		return nil, fmt.Errorf("acknowledge provisioned Docker disks: %w", err)
	}
	working, err := m.storage.Path(*resources.Working)
	if err != nil {
		return nil, fmt.Errorf("resolve working disk: %w", err)
	}
	volumes, err := m.storage.Path(*resources.Volumes)
	if err != nil {
		return nil, fmt.Errorf("resolve volume disk: %w", err)
	}
	active, err := m.storage.Activate(ctx, binding.token)
	if err != nil {
		return nil, fmt.Errorf("reserve Docker disks: %w", err)
	}
	binding.token = active.Token
	m.mu.Lock()
	m.managed[protocol.TopicResourceIdentity(topic, generation)] = binding
	m.mu.Unlock()
	return []microsandbox.SandboxOption{microsandbox.WithMounts(map[string]microsandbox.MountConfig{
		DockerWorkingMount: microsandbox.Mount.Disk(working, microsandbox.DiskOptions{Format: "raw", Fstype: "ext4"}),
		DockerVolumesMount: microsandbox.Mount.Disk(volumes, microsandbox.DiskOptions{Format: "raw", Fstype: "ext4"}),
	})}, nil
}

func (m *Manager) workingTemplate(project protocol.ProjectDescriptor, fresh bool) (storage.Template, func()) {
	template := storage.Template{Seed: storage.WorkingSeed{Reason: "golden disk unavailable"}}
	noop := func() {}
	// Ad-hoc sandboxes own per-topic Docker disks but no project golden cache.
	if project == (protocol.ProjectDescriptor{}) {
		template.Seed.Reason = "no project golden disk"
		return template, noop
	}
	// Existing working disks keep their content and seed; cache failures cannot
	// change retained bytes or affect an ordinary restart.
	if !fresh || m.golden == nil {
		return template, noop
	}
	key, err := project.BuilderKey()
	if err != nil {
		template.Seed.Reason = fmt.Sprintf("resolve golden disk project: %v", err)
		return template, noop
	}
	g, source, err := m.golden.Current(key)
	if err != nil {
		// Current can open a descriptor before releasing its store lock fails.
		if source != nil {
			err = errors.Join(err, source.Close())
		}
		template.Seed.Reason = fmt.Sprintf("read golden disk: %v", err)
		return template, noop
	}
	// Missing or failed-only entries have no disk. Staleness is deliberately
	// not checked: an older installed cache is still useful for a fresh topic.
	if source == nil {
		return template, noop
	}
	template.Source = source
	template.Seed = storage.WorkingSeed{GoldenID: g.ID}
	return template, func() {
		// The verified working disk is already published; closing its read-only
		// cache source cannot invalidate it or turn cache cleanup into a boot failure.
		if err := source.Close(); err != nil {
			slog.Default().Warn("close golden disk source", "error", err)
		}
	}
}

func (m *Manager) bindStorageMetadata(ctx context.Context, binding managedBinding, topic string, generation uint64) error {
	settings, err := json.Marshal(binding.command.Settings)
	if err != nil {
		return fmt.Errorf("encode applied disk settings: %w", err)
	}
	snapshot, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	if err := m.storage.BindMetadata(ctx, binding.token, storage.Metadata{
		Version: 1, RootSnapshot: snapshot, WorkingIdentity: binding.command.WorkingIdentity,
		VolumeIdentity: binding.command.VolumeIdentity, VolumeIncarnation: binding.command.VolumeIncarnation,
		AppliedSettings: settings,
	}); err != nil {
		return fmt.Errorf("bind root and Docker disk association: %w", err)
	}
	return nil
}

// stoppedDisks is the store's stop evidence for a topic's disks after a
// confirmed VM stop, or nil when the store never held disks for it.
func (m *Manager) stoppedDisks(ctx context.Context, topic string, generation uint64) (*storage.Stopped, error) {
	if m.storage == nil {
		return nil, nil
	}
	if binding, ok := m.binding(topic, generation); ok {
		if err := m.configureStorage(ctx, topic, generation, binding.revision, binding.command); err != nil {
			return nil, err
		}
	}
	observed, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return nil, err
	}
	if observed.Resources.Token.Topic == "" {
		return nil, nil
	}
	// Generic generation cleanup cannot touch a newer execution's disks.
	if observed.Resources.Token.Generation != generation {
		return nil, errors.New("managed disk generation changed")
	}
	return &storage.Stopped{Token: observed.Resources.Token, Acknowledged: true}, nil
}

// releaseManagedDisks gives the stopped disks' growth reservation back and
// keeps both disks for the next boot.
func (m *Manager) releaseManagedDisks(ctx context.Context, topic string, generation uint64) error {
	stopped, err := m.stoppedDisks(ctx, topic, generation)
	if err != nil || stopped == nil {
		return err
	}
	if err := m.storage.Release(ctx, *stopped); err != nil {
		return fmt.Errorf("release disk reservation: %w", err)
	}
	return nil
}

func (m *Manager) reclaimWorking(ctx context.Context, topic string, generation uint64) error {
	stopped, err := m.stoppedDisks(ctx, topic, generation)
	if err != nil || stopped == nil {
		return err
	}
	if err := m.storage.Release(ctx, *stopped); err != nil {
		return fmt.Errorf("release working reservation: %w", err)
	}
	if err := m.storage.ReclaimWorking(ctx, *stopped); err != nil {
		return fmt.Errorf("reclaim working disk: %w", err)
	}
	return nil
}

// ReclaimDockerWorking is Stop and Archive: a safe stop that retains the root
// and the complete volume store and deletes the working disk on the host.
func (m *Manager) ReclaimDockerWorking(ctx context.Context, topic string, generation uint64) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	release, err := m.locks.acquire(ctx, identity)
	if err != nil {
		return err
	}
	defer release()
	m.closeRelayTargets(ctx, identity)
	if err := m.archiveManagedRoot(ctx, topic, generation, false); err != nil {
		return err
	}
	return m.reclaimWorking(ctx, topic, generation)
}

// PurgeDockerData leaves the root snapshot stopped and records deliberate Docker loss.
func (m *Manager) PurgeDockerData(ctx context.Context, topic string, generation uint64) error {
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return err
	}
	defer release()
	if m.storage == nil {
		return errors.New("managed storage store is not configured")
	}
	if err := m.archiveManagedRoot(ctx, topic, generation, false); err != nil {
		return err
	}
	if binding, ok := m.binding(topic, generation); ok {
		if err := m.configureStorage(ctx, topic, generation, binding.revision, binding.command); err != nil {
			return err
		}
	}
	observed, err := m.storage.Observe(ctx, topic)
	if err != nil {
		return err
	}
	if observed.Resources.Token.Topic == "" {
		return nil
	}
	if observed.Resources.Token.Generation != generation {
		return errors.New("managed disk generation changed")
	}
	stopped := storage.Stopped{Token: observed.Resources.Token, Acknowledged: true}
	if err := m.storage.Release(ctx, stopped); err != nil {
		return err
	}
	if err := m.storage.Purge(ctx, stopped); err != nil {
		return fmt.Errorf("purge Docker disks: %w", err)
	}
	return nil
}

// archiveManagedRoot stops and snapshots the topic's root. requireRoot is
// Archive's contract: archiving nothing is an error, and the runtime says so.
// Stop, activation and Delete Docker data tolerate an already-archived root,
// because their work is the disks and the root is already filed.
func (m *Manager) archiveManagedRoot(ctx context.Context, topic string, generation uint64, requireRoot bool) error {
	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	_, err = m.runtime.GetSandbox(ctx, name)
	if microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		if requireRoot {
			return fmt.Errorf("find root to archive: %w", err)
		}
		if m.storage != nil {
			observed, err := m.storage.Observe(ctx, topic)
			if err != nil {
				return err
			}
			if observed.Resources.Working != nil || observed.Resources.Volumes != nil {
				has, err := m.hasSnapshot(ctx, topic, generation)
				if err != nil {
					return err
				}
				// Disk custody proves this topic had storage. Reclamation cannot
				// call a missing expected root a successful archival publication.
				if !has {
					return errors.New("managed root and retained root snapshot are missing")
				}
			}
		}
		// No sandbox remains, so an earlier archive completed its disk
		// publication and removal even if pruning failed afterwards.
		return m.pruneSnapshots(ctx, topic, generation)
	}
	if err != nil {
		return fmt.Errorf("find root to archive: %w", err)
	}
	m.closeRelayTargets(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err := m.stopAndCapture(ctx, topic, generation, nil); err != nil {
		return err
	}
	if err := m.removeSandbox(ctx, topic, generation); err != nil {
		return err
	}
	// The sandbox is gone, so the new head is the only disk the topic has, and
	// the members it superseded go.
	return m.pruneSnapshots(ctx, topic, generation)
}

// ForceStop is an explicitly unclean shutdown. It never deletes or snapshots data.
func (m *Manager) ForceStop(ctx context.Context, topic string, generation uint64) error {
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return err
	}
	defer release()
	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find VM to force stop: %w", err)
	}
	m.closeRelayTargets(ctx, protocol.TopicResourceIdentity(topic, generation))
	labels, err := m.rootLabels(ctx, topic, generation)
	if err != nil {
		return err
	}
	metadata, err := parseManagedLabels(labels)
	if err != nil {
		return err
	}
	// Defend the record: a root booted before managed storage carries no
	// labels to write the unclean fact into, and a kill nobody remembers is
	// worse than no kill. Such a VM is not under this contract; recreate it.
	if metadata == nil {
		return errors.New("this VM predates managed storage and cannot be force-stopped: destroy and recreate it")
	}
	if err := handle.Kill(ctx); err != nil {
		return fmt.Errorf("force-stopping VM: %w", err)
	}
	if err := m.stop(ctx, topic, generation); err != nil {
		return err
	}
	// The runtime takes a label change only on a stopped sandbox, so the
	// unclean-shutdown record follows the confirmed kill; the root it names
	// is exactly the one that was not shut down cleanly.
	written, err := withManagedLabels(labels, metadata.Command, true)
	if err != nil {
		return err
	}
	if _, err := handle.Modify(ctx, microsandbox.ModifyOptions{Labels: written}); err != nil {
		return fmt.Errorf("record unclean shutdown: %w", err)
	}
	if m.storage != nil {
		observed, err := m.storage.Observe(ctx, topic)
		if err != nil {
			return err
		}
		if observed.Resources.Token.Topic != "" && observed.Resources.Token.Generation == generation {
			return m.storage.Release(ctx, storage.Stopped{Token: observed.Resources.Token, Acknowledged: true})
		}
	}
	return nil
}

func (m *Manager) releaseFailedBoot(parent context.Context, topic string, generation uint64) error {
	const releaseBudget = 30 * time.Second
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), releaseBudget)
	defer cancel()
	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if err != nil && !microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return err
	}
	// Failed readiness and ambiguous runtime boot failures may leave a live VM.
	// Its active disks and reservation must remain until a confirmed stop.
	if err == nil && handle.Status() != microsandbox.SandboxStatusStopped && handle.Status() != microsandbox.SandboxStatusCrashed {
		return nil
	}
	if err := m.stop(ctx, topic, generation); err != nil {
		return err
	}
	if m.storage != nil {
		observed, err := m.storage.Observe(ctx, topic)
		if err != nil {
			return err
		}
		if observed.Resources.Token.Topic != "" && observed.Resources.Token.Generation == generation {
			if err := m.storage.Release(ctx, storage.Stopped{Token: observed.Resources.Token, Acknowledged: true}); err != nil {
				return err
			}
		}
	}
	m.mu.Lock()
	delete(m.rootReservations, name)
	m.mu.Unlock()
	return nil
}
