package protocol

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// SandboxResourcePrefix names a topic's VM and the snapshot group its disk is
// captured into: the runtime groups a sandbox's snapshots under its name.
const SandboxResourcePrefix = "distributed-topic-"

// TopicResourceIdentity is the shared identity of generation-bound node state
// that has no external namespace of its own: prepared marks, operation output,
// signing material, and OAuth sentinels.
func TopicResourceIdentity(topicID string, generation uint64) string {
	if generation == 0 {
		return topicID
	}
	return topicID + "-g" + strconv.FormatUint(generation, 10)
}

func SandboxResourceIdentity(topicID string, generation uint64) string {
	return SandboxResourcePrefix + TopicResourceIdentity(topicID, generation)
}

func DockerWorkingResourceIdentity(topicID string, generation uint64) string {
	return "distributed-docker-working-" + TopicResourceIdentity(topicID, generation)
}

// Volume incarnation belongs to the topic, not its environment generation.
func DockerVolumeResourceIdentity(topicID string, incarnation uint64) string {
	return "distributed-docker-volumes-" + topicID + "-v" + strconv.FormatUint(incarnation, 10)
}

// ParseTopicResourceIdentity separates a node-state identity. Unsuffixed
// identities are preserved generation-zero state; a present but malformed
// generation suffix is never reclassified as legacy.
func ParseTopicResourceIdentity(identity string) (string, uint64, bool) {
	cut := strings.LastIndex(identity, "-g")
	if cut == -1 {
		return identity, 0, identity != ""
	}
	if cut < 1 {
		return "", 0, false
	}
	suffix := identity[cut+2:]
	generation, err := strconv.ParseUint(suffix, 10, 64)
	if err != nil || generation == 0 || suffix != strconv.FormatUint(generation, 10) {
		return "", 0, false
	}
	return identity[:cut], generation, true
}

// TerminalIDPrefix starts every terminal id, followed by an underscore.
const TerminalIDPrefix = "trm"

// IsTerminalID reports whether id has the terminal id form.
func IsTerminalID(id string) bool {
	return strings.HasPrefix(id, TerminalIDPrefix+"_")
}

// ValidateCleanupAck checks a node's cleanup acknowledgement against the
// manifest the hub sent. trusted reports whether the acknowledgement may be
// recorded; err names the first category the node could not clean up, or why
// the acknowledgement is not trusted.
//
// A failed category may only name leftovers from its manifest, with one
// exception: the hub keeps no record of a topic's terminals, so the terminals
// category accepts any terminal id for a shell that did not end.
func ValidateCleanupAck(ack CleanupAck, manifest TopicResources) (trusted bool, err error) {
	if ack.CompletedAt.IsZero() {
		return false, errors.New("the node's cleanup acknowledgement has no completion time")
	}
	results := []struct {
		name      string
		result    CleanupResult
		exact     []string
		terminals bool
	}{
		{"terminals", ack.Terminals, manifest.Terminals, true},
		{"VMs", ack.VMs, manifest.VMs, false},
		{"snapshots", ack.Snapshots, manifest.Snapshots, false},
		{"prepared state", ack.Prepared, manifest.Prepared, false},
		{"operation output", ack.Output, manifest.Output, false},
		{"signing material", ack.Signing, manifest.Signing, false},
		{"sentinels", ack.Sentinels, manifest.Sentinels, false},
		{"minted credentials", ack.Minted, manifest.Minted, false},
		{"Docker working disks", ack.DockerWorking, manifest.DockerWorking, false},
		{"Docker volume disks", ack.DockerVolumes, manifest.DockerVolumes, false},
	}
	var cleanupErr error
	for _, category := range results {
		switch category.result.Outcome {
		case CleanupRemoved, CleanupAbsent:
			if len(category.result.Leftovers) != 0 {
				return false, fmt.Errorf("the node reported %s removed with leftovers", category.name)
			}
		case CleanupFailed:
			if category.result.Code == "" || category.result.Message == "" || len(category.result.Leftovers) == 0 {
				return false, fmt.Errorf("the node reported incomplete %s cleanup without typed leftovers", category.name)
			}
			for _, leftover := range category.result.Leftovers {
				requested := slices.Contains(category.exact, leftover) || category.terminals && IsTerminalID(leftover)
				if !requested {
					return false, fmt.Errorf("the node reported an unrequested %s cleanup leftover %q", category.name, leftover)
				}
			}
			if cleanupErr == nil {
				cleanupErr = fmt.Errorf("the node left %s: %s", category.name, category.result.Message)
			}
		default:
			return false, fmt.Errorf("the node returned an invalid %s cleanup result %q", category.name, category.result.Outcome)
		}
	}
	return true, cleanupErr
}
