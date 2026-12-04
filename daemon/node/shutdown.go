package node

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// linuxShutdownStopBudget bounds how long a Linux node that is exiting spends
// stopping its sandbox VMs, all of them together. A guest normally shuts down
// and is captured in a few seconds; the budget leaves a guest systemd room to
// flush. The systemd units give the node this budget plus margin
// (TimeoutStopSec=120) before they kill what is left (packaging/systemd,
// docs/idl/0112).
const linuxShutdownStopBudget = 60 * time.Second

// darwinShutdownStopBudget is the same bound on macOS. launchd kills a job 20
// seconds after SIGTERM unless the job's plist sets ExitTimeOut. The Homebrew
// formula declares a longer one (stop_timeout in
// packaging/homebrew/distributed-node.rb.in), which `brew services` stops
// honor. Where launchd applies its default regardless, such as at logout or
// shutdown, the node's whole exit still fits: 8 seconds of stops, 5 seconds
// of hub report wait and 5 seconds of API server shutdown grace are 18
// seconds, under the 20-second default.
const darwinShutdownStopBudget = 8 * time.Second

// ShutdownStopBudget is the stop budget for the platform the node runs on.
func ShutdownStopBudget() time.Duration {
	return shutdownStopBudget(goruntime.GOOS)
}

func shutdownStopBudget(goos string) time.Duration {
	if goos == "darwin" {
		return darwinShutdownStopBudget
	}
	return linuxShutdownStopBudget
}

// StopSandboxes stops every ready sandbox VM before the node exits, the way
// the idle sweep stops one: its terminals and SSH streams end, the guest shuts
// down and flushes its disk, the disk is captured into the topic's snapshot,
// and the topic is reported stopped to the hub. Start boots it again.
//
// The VMs stop in parallel until ctx ends. A VM that has not stopped by then
// is left to the service manager, which kills it; the next start finds it
// stopped and reports it stopped from its prepared mark (stoppedAsArchived).
// From the first call the node accepts no lifecycle command. A command
// accepted before it runs to its end within ctx, and its topic is stopped
// after it if it left the VM ready.
func (n *Node) StopSandboxes(ctx context.Context) {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	n.prepMu.Lock()
	n.stoppingSandboxes = true
	var ready []string
	for topic, preparation := range n.prep {
		if preparation.status == prepReady {
			ready = append(ready, topic)
		}
	}
	// A topic with a lifecycle command in flight may boot its VM while the
	// stop runs; stopForShutdown waits for the command to end, then stops
	// that VM.
	for topic := range n.lifecycleInFlight {
		if !slices.Contains(ready, topic) {
			ready = append(ready, topic)
		}
	}
	n.prepMu.Unlock()
	if manager == nil || len(ready) == 0 {
		return
	}

	started := time.Now()
	n.log().Info("stopping sandbox VMs before the node exits", "topics", len(ready), "budget", ShutdownStopBudget().String())
	var stopping sync.WaitGroup
	var stopped, left atomic.Int32
	for _, topic := range ready {
		stopping.Go(func() {
			switch n.stopForShutdown(ctx, manager, topic) {
			case shutdownStopped:
				stopped.Add(1)
			case shutdownLeft:
				left.Add(1)
			case shutdownNothing:
			}
		})
	}
	stopping.Wait()
	n.log().Info("sandbox VM stop before the node exits finished", "stopped", stopped.Load(), "left", left.Load(), "took", time.Since(started).Round(time.Millisecond).String())
}

// shutdownOutcome is what stopForShutdown did with one topic's VM.
type shutdownOutcome int

const (
	// shutdownNothing: the topic had no ready VM by the time its stop ran.
	shutdownNothing shutdownOutcome = iota
	// shutdownStopped: the VM was stopped and snapshotted.
	shutdownStopped
	// shutdownLeft: the VM was not stopped; the service manager kills it.
	shutdownLeft
)

// stopForShutdown is one topic's part of StopSandboxes.
func (n *Node) stopForShutdown(ctx context.Context, manager SandboxManager, topic string) shutdownOutcome {
	// A command registered before the stop began may not yet hold the
	// topic's operation lock. Taking the lock first would let the command
	// boot a VM after this stop returned, so the stop waits for every such
	// command to end, then takes the lock and claims what it left.
	if err := n.awaitLifecycleCommands(ctx, topic); err != nil {
		n.log().Error("a sandbox VM was not stopped before the node exits: its lifecycle command did not finish", "topic", topic, "error", err)
		return shutdownLeft
	}
	operation := n.topicOperation(topic)
	if err := operation.LockContext(ctx); err != nil {
		n.log().Error("a sandbox VM was not stopped before the node exits: its lifecycle operation did not finish", "topic", topic, "error", err)
		return shutdownLeft
	}
	defer operation.Unlock()
	claimed := n.claimIdleStop(topic, false)
	if claimed == nil {
		return shutdownNothing
	}
	started := time.Now()
	// The VM stops either way; a terminal or SSH helper that will not end is
	// ended with it, and logged.
	if err := n.stopManagedTopicProcesses(topic); err != nil {
		n.log().Warn("could not end a topic's terminals before its VM stops", "topic", topic, "error", err)
	}
	if err := n.retireSSH(ctx, protocol.TopicResourceIdentity(topic, claimed.generation)); err != nil {
		n.log().Warn("could not retire a topic's SSH access before its VM stops", "topic", topic, "error", err)
	}
	if err := manager.Archive(ctx, topic, claimed.generation); err != nil {
		n.finishIdleStop(topic, claimed.preparation, false)
		n.log().Error("a sandbox VM was not stopped before the node exits; the service manager kills it, and the next start reports the topic stopped",
			"topic", topic, "error", err)
		return shutdownLeft
	}
	// The archive stopped the VM even when another preparation replaced the
	// claimed one meanwhile; that preparation keeps its own status.
	if !n.finishIdleStop(topic, claimed.preparation, true) {
		return shutdownStopped
	}
	n.lifecycleIdleStopped(topic, claimed.observedOperationID, claimed.generation)
	n.log().Info("sandbox VM stopped and snapshotted before the node exits", "topic", topic,
		"took", time.Since(started).Round(time.Millisecond).String())
	return shutdownStopped
}

// awaitLifecycleCommands waits until the topic has no lifecycle command in
// flight, or ctx ends. StopSandboxes has set stoppingSandboxes, so no command
// registers after the wait begins.
func (n *Node) awaitLifecycleCommands(ctx context.Context, topic string) error {
	for {
		n.prepMu.Lock()
		inFlight := n.lifecycleInFlight[topic]
		n.prepMu.Unlock()
		if inFlight == nil {
			return nil
		}
		if n.awaitingLifecycleCommands != nil {
			n.awaitingLifecycleCommands(topic)
		}
		select {
		case <-inFlight.ended:
		case <-ctx.Done():
			return fmt.Errorf("waiting for the lifecycle commands of topic %s: %w", topic, ctx.Err())
		}
	}
}

// ErrStopping answers a lifecycle command that arrives while StopSandboxes
// runs. The node takes no custody of it; the API drops the request without an
// answer, which the hub treats as an undelivered command and delivers again
// once the node is back.
var ErrStopping = errors.New("the node is stopping its sandboxes and exiting")
