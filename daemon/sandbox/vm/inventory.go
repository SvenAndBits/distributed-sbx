package vm

import (
	"cmp"
	"slices"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// TopicResources is everything on this machine that belongs to one topic: the
// sandbox, the snapshot, or both — a topic can have either on its own. An
// archived topic has a snapshot and no sandbox; a topic that has never been
// archived has a sandbox and no snapshot.
//
// Docker disks are separately owned host artifacts and survive root snapshots.
type TopicResources struct {
	// Topic is the topic id the names below were derived from.
	Topic string
	// Generation is parsed from both resource names and must agree when a topic
	// has a sandbox and snapshot together.
	Generation uint64
	// Sandbox is the sandbox's name, empty when the topic has none.
	Sandbox string
	// Snapshot is the topic's snapshot group, empty when it holds no
	// snapshot. The group carries the sandbox's name.
	Snapshot      string
	DockerWorking []string
	DockerVolumes []string
}

// Identities is what this topic occupies on the machine, for an operator
// reading a reset's report or a failure that names what it could not remove.
func (r TopicResources) Identities() []string {
	names := []string{}
	if r.Sandbox != "" {
		names = append(names, r.Sandbox)
	}
	// The snapshot group carries the sandbox's name, so a topic holding both
	// occupies that name once.
	if r.Snapshot != "" && r.Snapshot != r.Sandbox {
		names = append(names, r.Snapshot)
	}
	names = append(names, r.DockerWorking...)
	names = append(names, r.DockerVolumes...)
	return names
}

// Reconciled is one topic a restarted node still holds, and which of the two
// shapes it holds it in: a running VM to reattach to, or a snapshot with no VM
// that the topic's next lifecycle start restores.
//
// A topic with neither holds nothing to reattach to and nothing this node will
// restore from. A stopped sandbox with no snapshot still holds its disk: a
// running topic whose VM a crash, a kill or a host reboot ended, or a hard
// reset or deletion interrupted between its halves (Manager.deleteSteps). The
// names cannot tell the two apart, so it is reported as Stopped and never as
// Archived; the node decides from its prepared marks and lifecycle custody
// (node.Node.stoppedAsArchived), and its next soft reset captures the disk.
type Reconciled struct {
	// Topic is the topic id, read back out of the name the resource carries.
	Topic      string
	Generation uint64
	// Archived is true for a topic whose disk is only a snapshot: it has no
	// VM running, and the next lifecycle start boots it back from there.
	Archived bool
	// Snapshot is true when the machine holds a snapshot for this topic,
	// archived or not. A running topic with one is a topic whose disk was
	// snapshotted and booted back — an archive restore or a soft reset — and
	// the caller that finds no other evidence the boot finished has somewhere
	// to send it that is not a hard reset.
	Snapshot bool
	// Stopped is true for a stopped sandbox with no snapshot. It is never
	// attached or archived here: whether its disk is a sandbox the operator
	// still has or one a deletion was removing is the node's to decide.
	Stopped bool
}

// Reconciliation is what a restarted manager can say about the machine, and it
// is the whole of the decision: `owned` is the inventory grouped by topic, and
// `running` is the set of sandbox names the runtime reports as running.
//
// A topic is running when its sandbox is up. Otherwise a snapshot makes it
// archived — including the topic that also has a stopped sandbox behind it: a
// host reboot leaves that remnant, it can open no terminal, and the snapshot is
// the disk the topic is restored from. A stopped sandbox alone is reported as
// Stopped; a topic with nothing is absent from the answer, and nothing here
// deletes anything either way.
//
// It is separate from the manager, and untagged, for GroupByTopic's reason:
// the SDK is needed to fetch the names and the statuses, not to decide what
// they mean.
func Reconciliation(owned []TopicResources, running map[string]bool) []Reconciled {
	found := make([]Reconciled, 0, len(owned))
	for _, entry := range owned {
		snapshot := entry.Snapshot != ""
		switch {
		case entry.Sandbox != "" && running[entry.Sandbox]:
			found = append(found, Reconciled{Topic: entry.Topic, Generation: entry.Generation, Snapshot: snapshot})
		case snapshot:
			found = append(found, Reconciled{Topic: entry.Topic, Generation: entry.Generation, Archived: true, Snapshot: true})
		case entry.Sandbox != "":
			found = append(found, Reconciled{Topic: entry.Topic, Generation: entry.Generation, Stopped: true})
		}
	}
	return found
}

// GroupByTopic folds the runtime's sandbox names and snapshot group names into
// one entry per topic, ordered by topic id so a report reads the same way
// twice. Names this node did not make are dropped — the prefix is the
// ownership model, and a
// sandbox somebody else runs on this machine is not ours to reap.
//
// It is separate from the manager, and untagged, because it is the whole of
// the ownership decision: the SDK is needed to fetch the names, not to decide
// which of them are ours.
func GroupByTopic(sandboxes, snapshots []string) []TopicResources {
	byIdentity := map[string]*TopicResources{}
	claim := func(topic string, generation uint64) *TopicResources {
		identity := protocol.TopicResourceIdentity(topic, generation)
		if held, ok := byIdentity[identity]; ok {
			return held
		}
		entry := &TopicResources{Topic: topic, Generation: generation}
		byIdentity[identity] = entry
		return entry
	}
	for _, name := range sandboxes {
		if topic, generation, ours := TopicOfSandbox(name); ours {
			entry := claim(topic, generation)
			entry.Sandbox = name
		}
	}
	for _, name := range snapshots {
		if topic, generation, ours := TopicOfSandbox(name); ours {
			entry := claim(topic, generation)
			entry.Snapshot = name
		}
	}

	owned := make([]TopicResources, 0, len(byIdentity))
	for _, resource := range byIdentity {
		owned = append(owned, *resource)
	}
	slices.SortFunc(owned, func(a, b TopicResources) int {
		if byTopic := cmp.Compare(a.Topic, b.Topic); byTopic != 0 {
			return byTopic
		}
		return cmp.Compare(a.Generation, b.Generation)
	})
	return owned
}
