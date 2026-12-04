// Package vm owns the microVMs a node runs topics in: creating them, keeping
// hold of them across a daemon restart, snapshotting them, resetting them and
// taking them away again.
//
// Most of it needs the microsandbox SDK, which is CGO over a Rust runtime,
// while everything this project ships today is a static pure-Go binary. So the
// manager and the tests that boot a real VM sit behind the `sandboxvm` build
// tag and nothing in the default build reaches them — every shipped artifact is
// built with CGO_ENABLED=0, and must go on being, until the node itself becomes
// a CGO binary. The naming, the state vocabulary and the per-topic locking do
// not need the SDK, so they are here untagged and `make ci` compiles and tests
// them.
package vm

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The namespace a topic occupies on the machine, derived from the topic id and
// nothing else, so a daemon that has forgotten everything can still find what
// it left behind — that is the whole of the reconciliation mechanism. A
// topic's disk snapshots are the members of one runtime snapshot group, and
// the group carries the sandbox's own name: the runtime's default group for a
// sandbox's captures.
const SandboxPrefix = protocol.SandboxResourcePrefix

// Sandbox names are limited to 128 UTF-8 bytes by the SDK, and the prefix eats
// into that.
const maxTopicIDLen = 96

// topicID is what a topic id may look like. Topic ids are minted as `tpc_…`,
// but the point of the check is that the name reaches a runtime, a filesystem
// and a log line intact, so it is the shape that is checked rather than the
// prefix.
var topicID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// SandboxName is the sandbox a topic's VM runs under, and the snapshot group
// its disk is captured into.
func SandboxName(topic string, generation uint64) (string, error) {
	if err := checkTopicID(topic); err != nil {
		return "", err
	}
	return protocol.SandboxResourceIdentity(topic, generation), nil
}

// TopicOfSandbox reports which topic a sandbox name belongs to. The second
// result is false for a name this node did not make, which is what keeps
// reconciliation from reaping somebody else's VM.
func TopicOfSandbox(name string) (string, uint64, bool) {
	identity, ok := strings.CutPrefix(name, SandboxPrefix)
	if !ok {
		return "", 0, false
	}
	return parseIdentity(identity)
}

func parseIdentity(identity string) (string, uint64, bool) {
	topic, generation, ok := protocol.ParseTopicResourceIdentity(identity)
	if !ok || checkTopicID(topic) != nil {
		return "", 0, false
	}
	return topic, generation, true
}

func checkTopicID(topic string) error {
	if topic == "" {
		return fmt.Errorf("topic id is empty")
	}
	if len(topic) > maxTopicIDLen {
		return fmt.Errorf("topic id %q is longer than %d bytes", topic, maxTopicIDLen)
	}
	if !topicID.MatchString(topic) {
		return fmt.Errorf("topic id %q is not letters, digits, underscore and dash", topic)
	}
	return nil
}

// MissingEnvironment is the failure for a topic whose sandbox has neither a VM
// nor a snapshot in the node's runtime home: its data is gone, and nothing
// replaces it with an empty one. A topic without retained Docker volumes is
// rebuilt by Destroy & recreate; one with them is deleted and created again,
// because a recreate keeps the volumes' custody and would refuse their absence.
// The runtime home is the one this process exports (setup.DataRoot.Export).
func MissingEnvironment(topic string, generation uint64) error {
	home := "this node's runtime home"
	if exported := os.Getenv(setup.RuntimeHomeEnv); exported != "" {
		home = "the runtime home " + exported
	}
	return fmt.Errorf("sandbox %s is not in %s: its VM and snapshot are gone."+
		" Destroy & recreate the topic; if it kept Docker volumes, delete the topic and create it again",
		protocol.SandboxResourceIdentity(topic, generation), home)
}
