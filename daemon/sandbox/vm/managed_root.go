//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

func (m *Manager) prepareManagedRoot(ctx context.Context, snapshot string, capacity int64) error {
	handle, err := microsandbox.Snapshot.Open(ctx, snapshot)
	if err != nil {
		return fmt.Errorf("inspect retained root: %w", err)
	}
	state := handle.State()
	// An unknown retained disk must not be implicitly replaced or resized by boot.
	if state.File == nil {
		return fmt.Errorf("retained root %s has no measurable capacity", snapshot)
	}
	size := state.File.SizeBytes
	if capacity <= 0 || uint64(capacity) < size {
		return fmt.Errorf("retained root cannot shrink from %d to %d bytes", size, capacity)
	}
	if uint64(capacity) > size {
		return fmt.Errorf("root growth from %d to %d bytes requires the runtime's interruption-safe snapshot grow-copy publication API", size, capacity)
	}
	return nil
}

func retainedRootObservation(ctx context.Context, topic string, generation uint64) (protocol.SandboxDiskObservation, error) {
	now := time.Now().UTC()
	result := protocol.SandboxDiskObservation{Identity: protocol.TopicResourceIdentity(topic, generation), MeasuredAt: &now, Unavailable: "runtime root allocation measurement unavailable"}
	name, err := SandboxName(topic, generation)
	if err != nil {
		return result, err
	}
	handle, err := microsandbox.Snapshot.Get(ctx, name)
	if microsandbox.IsKind(err, microsandbox.ErrSnapshotNotFound) {
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("find root snapshot: %w", err)
	}
	artifact, err := handle.Open(ctx)
	if err != nil {
		return result, fmt.Errorf("open root snapshot: %w", err)
	}
	state := artifact.State()
	if state.File == nil {
		return result, nil
	}
	// The runtime manifest names a child artifact, never arbitrary host files.
	if !filepath.IsLocal(state.File.UpperFile) {
		return result, fmt.Errorf("invalid root snapshot upper path")
	}
	info, err := os.Stat(filepath.Join(artifact.Path(), state.File.UpperFile))
	if err != nil {
		return result, fmt.Errorf("inspect root snapshot allocation: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return result, fmt.Errorf("root snapshot block allocation unavailable")
	}
	allocated := stat.Blocks * 512
	capacity := info.Size()
	result.HostAllocatedBytes = &allocated
	result.CapacityBytes = &capacity
	result.Unavailable = "guest usage unavailable while stopped; snapshot blocks may share reflink extents"
	return result, nil
}
