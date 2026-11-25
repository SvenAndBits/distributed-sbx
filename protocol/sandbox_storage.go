package protocol

import "time"

// SandboxStorageCapacities are logical limits, not physical allocation.
type SandboxStorageCapacities struct {
	RootBytes    int64 `json:"rootBytes"`
	WorkingBytes int64 `json:"workingBytes"`
	VolumeBytes  int64 `json:"volumeBytes"`
}

type SandboxDockerSettings struct {
	Enabled    bool                     `json:"enabled"`
	Capacities SandboxStorageCapacities `json:"capacities"`
}

// SandboxStorageCommand is pinned when lifecycle custody is accepted.
type SandboxStorageCommand struct {
	Settings          SandboxDockerSettings `json:"settings"`
	WorkingIdentity   string                `json:"workingIdentity"`
	VolumeIdentity    string                `json:"volumeIdentity"`
	VolumeIncarnation uint64                `json:"volumeIncarnation"`
	// VolumeExpected is hubd's durable knowledge that this incarnation of the
	// volume store was provisioned: a node that then finds none has lost
	// retained data and must not boot an empty disk in its place.
	VolumeExpected   bool  `json:"volumeExpected"`
	HostReserveBytes int64 `json:"hostReserveBytes"`
}

// Optional measurements distinguish unavailable data from a measured zero.
type SandboxDiskObservation struct {
	Identity           string     `json:"identity"`
	CapacityBytes      *int64     `json:"capacityBytes,omitempty"`
	GuestUsedBytes     *int64     `json:"guestUsedBytes,omitempty"`
	HostAllocatedBytes *int64     `json:"hostAllocatedBytes,omitempty"`
	ReclaimableBytes   *int64     `json:"reclaimableBytes,omitempty"`
	MeasuredAt         *time.Time `json:"measuredAt,omitempty"`
	// NeedsRecovery: an unclean stop left this disk's journal unreplayed. The
	// bytes are there; the node repairs a copy before the next boot attaches it.
	NeedsRecovery bool   `json:"needsRecovery,omitempty"`
	Unavailable   string `json:"unavailable,omitempty"`
}

type SandboxDockerObservation struct {
	Applied SandboxDockerSettings `json:"applied"`
	Health  string                `json:"health"`
	// Reason is the engine probe's own failure, bounded to 1 KiB: one line for
	// the status card beside an unhealthy Health. Service journals are not
	// carried here — the operator reads them in the sandbox terminal.
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
}

type SandboxStorageObservation struct {
	At              time.Time                 `json:"at"`
	Root            SandboxDiskObservation    `json:"root"`
	Working         SandboxDiskObservation    `json:"working"`
	Volumes         SandboxDiskObservation    `json:"volumes"`
	WorkingSeed     *SandboxWorkingSeed       `json:"workingSeed,omitempty"`
	Docker          *SandboxDockerObservation `json:"docker,omitempty"`
	UncleanShutdown bool                      `json:"uncleanShutdown,omitempty"`
	// NothingRunning: no VM was running for this generation when the
	// observation was taken. A force stop of such a topic stopped nothing, so
	// it is a success with no unclean shutdown to record.
	NothingRunning bool `json:"nothingRunning,omitempty"`
}

// SandboxWorkingSeed names the template used, or why a fresh disk started empty.
type SandboxWorkingSeed struct {
	GoldenID string `json:"goldenId,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type SandboxStorageReport struct {
	TopicID     string                    `json:"topicId"`
	OperationID string                    `json:"operationId"`
	Generation  uint64                    `json:"generation"`
	Daemon      string                    `json:"daemon"`
	Seq         uint64                    `json:"seq"`
	Observation SandboxStorageObservation `json:"observation"`
}

type TopicSandboxStorage struct {
	TopicID           string                     `json:"topicId"`
	Revision          uint64                     `json:"revision"`
	Desired           SandboxDockerSettings      `json:"desired"`
	Applied           *SandboxDockerSettings     `json:"applied,omitempty"`
	Observation       *SandboxStorageObservation `json:"observation,omitempty"`
	RestartRequired   bool                       `json:"restartRequired"`
	Stale             bool                       `json:"stale"`
	WorkingIdentity   string                     `json:"workingIdentity"`
	VolumeIdentity    string                     `json:"volumeIdentity"`
	VolumeIncarnation uint64                     `json:"volumeIncarnation"`
	PurgedAt          string                     `json:"purgedAt,omitempty"`
	UncleanShutdownAt string                     `json:"uncleanShutdownAt,omitempty"`
}

type NodeSandboxStorage struct {
	HostReserveBytes int64 `json:"hostReserveBytes"`
}
