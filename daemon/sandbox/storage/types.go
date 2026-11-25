// Package storage owns topic Docker disks independently of runtime root snapshots.
// The directory must be private to the node. Runtime attachments must be serialized
// with custody changes: an acknowledged stop means VM exit and all disks detached.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"
)

const (
	GiB               int64 = 1 << 30
	WorkingMount            = "/var/lib/distributed-docker"
	VolumesMount            = "/var/lib/distributed-docker/docker/volumes"
	minimumCapacity   int64 = 16 << 20
	capacityAlignment int64 = 1 << 20
	manifestVersion         = 2
	// metadataVersion is the caller-facing Metadata contract version.
	metadataVersion = 1
)

type Kind string

const (
	Working Kind = "working"
	Volumes Kind = "volumes"
)

var (
	ErrStale     = errors.New("storage custody is stale")
	ErrStopped   = errors.New("storage requires acknowledged VM exit and disk detach")
	ErrInventory = errors.New("storage inventory is unknown or corrupt")
	ErrSpace     = errors.New("insufficient host space for storage reservation")
	ErrPurged    = errors.New("docker volumes were explicitly purged; acknowledgment required")
	// ErrRecovery names the repair a dirty disk needs. Retained bytes are never
	// touched in place: RecoverFilesystem repairs a copy into a new artifact.
	ErrRecovery = errors.New("filesystem needs journal recovery")
)

type Token struct {
	Topic                 string
	Generation, Operation uint64
	Nonce                 string
}
type Stopped struct {
	Token        Token
	Acknowledged bool
}
type (
	Capacities struct{ Working, Volumes int64 }
	Inventory  struct {
		Known                   bool
		AdditionalReservedBytes int64
	}
)

type Options struct {
	ReserveBytes *int64
	Backend      Backend
	Inventory    func(context.Context) (Inventory, error)
}
type Artifact struct {
	ID       string
	UUID     string
	Capacity int64
	Seed     *WorkingSeed `json:",omitempty"`
}

// WorkingSeed stays with a disk through growth and recovery, until reclamation.
type WorkingSeed struct {
	GoldenID string `json:"goldenId,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Template supplies an open golden descriptor, or the reason none is available.
// The caller owns Source and keeps it open until EnsureFromTemplate returns.
type Template struct {
	Source *os.File
	Seed   WorkingSeed
}

// Metadata binds runtime-owned logical identities and settings to physical
// artifacts. AppliedSettings is the caller's versioned JSON contract; storage
// preserves it without depending on a wire protocol or runtime SDK.
type Metadata struct {
	Version           int
	RootSnapshot      string
	WorkingIdentity   string
	VolumeIdentity    string
	VolumeIncarnation uint64
	AppliedSettings   json.RawMessage
}

type Resources struct {
	Token            Token
	Working, Volumes *Artifact
	Active           bool
	Purged           bool
	Metadata         *Metadata
}
type (
	// Filesystem is an offline measurement. NeedsRecovery means the image was
	// left with an unreplayed journal by an unclean stop: it is intact but
	// unmeasurable and unattachable until RecoverFilesystem repairs a copy.
	// Usage numbers are absent in that case; corruption is an error instead.
	Filesystem struct {
		CapacityBytes, UsedBytes int64
		NeedsRecovery            bool
	}
	DiskObservation struct {
		Artifact           Artifact
		HostAllocatedBytes int64
		Filesystem         *Filesystem
		NeedsRecovery      bool
	}
)

type Observation struct {
	ReserveBytes     int64
	Resources        Resources
	Working, Volumes *DiskObservation
	ObservedAt       time.Time
}

// Backend operates on raw ext4 files. Create, GrowCopy and Clone create the target
// exclusively and return only after verification. Copies never modify their source.
// GrowCopy must not share extents: working-disk removal must release its data.
// Clone may share extents with its template. Failed targets belong to the caller,
// which removes them through its pending-artifact cleanup before publication.
// Inspect is offline and must not mutate the image; a disk left dirty by an
// unclean stop is reported as NeedsRecovery rather than refused. A runtime
// adapter may supply these tools on hosts which do not install e2fsprogs.
type Backend interface {
	// Create formats a new sparse ext4 image of the given capacity holding
	// exactly the listed directories, so a mount target a later disk needs
	// exists before anything is attached.
	Create(context.Context, string, int64, []string) error
	Inspect(context.Context, string) (Filesystem, error)
	GrowCopy(context.Context, string, string, int64) error
	Clone(context.Context, *os.File, string, int64) error
}

// Layout is what a freshly formatted disk of a kind holds: the working disk
// carries the mount point the retained volume store attaches to, and the
// containerd root beside Docker's, so the guest's storage guard finds every
// path it verifies on the disk rather than on the root filesystem.
func Layout(kind Kind) []string {
	if kind == Working {
		return []string{"docker/volumes", "containerd"}
	}
	return nil
}

// RecoveryBackend can replay/repair a detached filesystem into a new artifact.
// The source must remain unchanged even if repair fails. Unsupported backends
// refuse recovery rather than trying a destructive repair of the retained copy.
type RecoveryBackend interface {
	RepairCopy(context.Context, string, string) error
}
