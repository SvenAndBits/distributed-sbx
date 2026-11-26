package node

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// ShutdownStopBudget bounds how long a node that is exiting spends stopping
// its sandbox VMs, all of them together. A guest normally shuts down and is
// captured in a few seconds; the budget leaves a guest systemd room to flush.
// The service units give the node this budget plus margin before the service
// manager kills what is left (packaging/systemd, docs/idl/0112).
const ShutdownStopBudget = 60 * time.Second

// StopSandboxes stops every ready sandbox VM before the node exits, the way
// the idle sweep stops one: its terminals and SSH streams end, the guest shuts
// down and flushes its disk, the disk is captured into the topic's snapshot,
// and the topic is reported stopped to the hub. Start boots it again.
//
// The VMs stop in parallel until ctx ends. A VM that has not stopped by then
// is left to the service manager, which kills it; the next start finds it
// stopped and reports it stopped from its prepared mark (stoppedAsArchived).
// From the first call the node accepts no lifecycle command, so nothing boots
// a VM while the others stop.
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
	n.prepMu.Unlock()
	if manager == nil || len(ready) == 0 {
		return
	}

	started := time.Now()
	n.log().Info("stopping sandbox VMs before the node exits", "topics", len(ready), "budget", ShutdownStopBudget.String())
	var stopped sync.WaitGroup
	for _, topic := range ready {
		stopped.Go(func() { n.stopForShutdown(ctx, manager, topic) })
	}
	stopped.Wait()
	n.log().Info("sandbox VMs stopped before the node exits", "topics", len(ready), "took", time.Since(started).Round(time.Millisecond).String())
}

// stopForShutdown is one topic's part of StopSandboxes.
func (n *Node) stopForShutdown(ctx context.Context, manager SandboxManager, topic string) {
	operation := n.topicOperation(topic)
	if err := operation.LockContext(ctx); err != nil {
		n.log().Error("a sandbox VM was not stopped before the node exits: its lifecycle operation did not finish", "topic", topic, "error", err)
		return
	}
	defer operation.Unlock()
	claimed := n.claimIdleStop(topic, false)
	if claimed == nil {
		return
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
		return
	}
	if !n.finishIdleStop(topic, claimed.preparation, true) {
		return
	}
	n.lifecycleIdleStopped(topic, claimed.observedOperationID, claimed.generation)
	n.log().Info("sandbox VM stopped and snapshotted before the node exits", "topic", topic,
		"took", time.Since(started).Round(time.Millisecond).String())
}

// ErrStopping answers a lifecycle command that arrives while StopSandboxes
// runs. The node takes no custody of it; the API drops the request without an
// answer, which the hub treats as an undelivered command and delivers again
// once the node is back.
var ErrStopping = errors.New("the node is stopping its sandboxes and exiting")
