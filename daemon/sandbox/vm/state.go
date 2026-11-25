package vm

import "fmt"

// State is what the manager can say about a topic's VM. The hub's phased topic
// states are built from this; it is deliberately four words rather than the
// runtime's own status vocabulary, which carries distinctions (draining,
// paused) that nothing above this package acts on.
type State string

const (
	// StateRunning: the VM is up, or on its way down but not yet down.
	StateRunning State = "running"
	// StateStopped: the sandbox exists and is not running.
	StateStopped State = "stopped"
	// StateArchived: no sandbox, but the topic's snapshot is on disk. Resume
	// boots from it.
	StateArchived State = "archived"
	// StateAbsent: nothing on this machine belongs to the topic.
	StateAbsent State = "absent"
)

// stateOfStatus maps a runtime sandbox status onto the vocabulary above.
//
// The statuses are string literals rather than the SDK's own constants because
// this file is in the default build and the SDK is not. A tagged test asserts
// the literals against the constants, so a rename upstream fails the microVM
// suite rather than every topic's state.
//
// An
// unknown status is an error rather than a default: the statuses are a closed
// set in the SDK, and a fifth one arriving in an upgrade is something to be
// told about rather than to silently call stopped.
func stateOfStatus(status string) (State, error) {
	switch status {
	case "running":
		return StateRunning, nil
	case "draining":
		// Still holding the machine's memory, still refusing a snapshot.
		// Running is the answer a caller can act on.
		return StateRunning, nil
	case "stopped", "crashed", "paused":
		return StateStopped, nil
	default:
		return "", fmt.Errorf("unknown sandbox status %q", status)
	}
}
