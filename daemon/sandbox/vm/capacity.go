package vm

import (
	"fmt"
	"sync"
)

// runningCap bounds how many VMs this node runs at once — SBX-17's resource
// bound, applied by the manager because the manager is the one place every
// start goes through. It is a reservation rather than a recount: a slot is
// admitted before a VM boots and released when the VM stops, so two creates
// racing toward the last slot cannot both win.
//
// Untagged deliberately: the guard has no SDK in it, so it builds and tests
// without the sandbox build tags the manager itself needs.
type runningCap struct {
	mu sync.Mutex
	// max is the configured cap. Zero is unlimited — a manager nobody
	// configured, which is what every non-serve caller of NewManager gets.
	max int
	// running holds the topics currently counted against the cap.
	running map[string]struct{}
}

// limit sets the cap. Call it before any VM is created.
func (c *runningCap) limit(max int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.max = max
}

// admit reserves a running slot for the topic, or refuses loudly with the cap
// identified — the SBX-17 capacity refusal. A topic already holding a slot is
// re-admitted: replacing its own VM takes no extra room.
func (c *runningCap) admit(topic string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.running == nil {
		c.running = map[string]struct{}{}
	}
	if _, holds := c.running[topic]; holds {
		return nil
	}
	if c.max > 0 && len(c.running) >= c.max {
		return fmt.Errorf(
			"this node runs at most %d sandboxes (--sandbox-max-vms): stop or archive one before starting another",
			c.max,
		)
	}
	c.running[topic] = struct{}{}
	return nil
}

// note records a topic as running without refusing — Reconcile's path. VMs
// that survived a restart are already running whatever the cap says now, and
// refusing to reattach would orphan a conversation, not stop a VM.
func (c *runningCap) note(topic string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running == nil {
		c.running = map[string]struct{}{}
	}
	c.running[topic] = struct{}{}
}

// release frees the topic's slot. Releasing a topic that holds none is fine —
// stop is called on paths that never admitted.
func (c *runningCap) release(topic string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.running, topic)
}
