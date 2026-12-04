package node

import (
	"context"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// SBX-17's idle stop: a sandboxed topic whose VM runs with nobody in it —
// no terminal, no SSH stream, nothing preparing — is stopped and
// snapshotted after the configured threshold, through the same archive seam
// the hub's own archive uses. Nothing is deleted: the snapshot is the topic,
// and an explicit lifecycle restart restores that snapshot before another
// terminal can open (SBX-16).

// idleTick is how often the detector looks. The threshold is hours, so a
// minute's granularity is exact enough and cheap enough.
const idleTick = time.Minute

// StartSandboxIdleStop runs the idle detector until ctx ends. A threshold of
// zero or less disables it — the caller says so, this does not guess.
func (n *Node) StartSandboxIdleStop(ctx context.Context, threshold time.Duration) {
	if threshold <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(idleTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n.SweepIdleSandboxes(ctx, time.Now(), threshold)
			}
		}
	}()
}

// SweepIdleSandboxes is one pass of the detector, with the clock injected so
// a test never sleeps. It stamps the moment a ready topic went quiet, clears
// the stamp the moment it is busy again, and archives a topic quiet for
// longer than the threshold. Archive failure is logged and retried on the
// next sweep — the stamp stands, and nothing is deleted either way.
func (n *Node) SweepIdleSandboxes(ctx context.Context, now time.Time, threshold time.Duration) {
	due := n.stampIdleTopics(now, threshold)
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return
	}

	for _, topic := range due {
		operation := n.topicOperation(topic)
		operation.Lock()
		func() {
			defer operation.Unlock()
			// Re-verified under the locks immediately before the stop: the stamp
			// pass released them, and a terminal that arrived in
			// between is an operator re-attaching at the threshold — they win,
			// and the topic's quiet clock starts over.
			claimed := n.claimIdleStop(topic, true)
			if claimed == nil {
				return
			}
			if err := n.retireSSH(ctx, protocol.TopicResourceIdentity(topic, claimed.generation)); err != nil {
				n.finishIdleStop(topic, claimed.preparation, false)
				n.sshNotice(topic, false, err.Error())
				return
			}
			if err := manager.Archive(ctx, topic, claimed.generation); err != nil {
				n.finishIdleStop(topic, claimed.preparation, false)
				n.log().Error("idle stop failed; will retry", "topic", topic, "error", err)
				return
			}
			if !n.finishIdleStop(topic, claimed.preparation, true) {
				return
			}
			n.lifecycleIdleStopped(topic, claimed.observedOperationID, claimed.generation)
			n.log().Info("idle sandbox stopped and snapshotted", "topic", topic,
				"idle", threshold.String())
		}()
	}
}

// stampIdleTopics updates the idle bookkeeping under the lifecycle locks and
// answers with the topics whose quiet has outlasted the threshold.
func (n *Node) stampIdleTopics(now time.Time, threshold time.Duration) []string {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.idleSince == nil {
		n.idleSince = map[string]time.Time{}
	}

	// The topics with live guest work: an open terminal or SSH stream.
	busy := map[string]bool{}
	for _, term := range n.terminals {
		busy[term.TopicID] = true
	}
	for topic := range n.guestSSHDStreams {
		busy[topic] = true
	}

	due := []string{}
	for topic, preparation := range n.prep {
		// Only a ready VM idles. A preparing topic is being worked on, a
		// failed or archived one runs no VM to stop.
		if preparation.status == prepStopping {
			continue
		}
		if preparation.status != prepReady || busy[topic] {
			delete(n.idleSince, topic)
			continue
		}
		since, stamped := n.idleSince[topic]
		if !stamped {
			n.idleSince[topic] = now
			continue
		}
		if now.Sub(since) >= threshold {
			due = append(due, topic)
		}
	}

	// Topics that left the prep map — deleted, reset — take their stamps with
	// them, so a stamp can never archive a topic it no longer describes.
	for topic := range n.idleSince {
		if _, held := n.prep[topic]; !held {
			delete(n.idleSince, topic)
		}
	}

	return due
}

// claimIdleStop re-takes both lifecycle locks, verifies the topic is still
// ready and quiet, and publishes the internal stopping state before Archive.
// The slow manager call runs only after both locks are released.
type idleStopClaim struct {
	preparation         *sandboxPrep
	observedOperationID string
	generation          uint64
}

// quiet requires no open terminal or SSH stream, which the idle sweep needs
// and a node shutdown, which ends them, does not.
func (n *Node) claimIdleStop(topic string, quiet bool) *idleStopClaim {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	p, held := n.prep[topic]
	if !held || p.status != prepReady {
		delete(n.idleSince, topic)
		return nil
	}
	if quiet && (len(n.topicTerminalsLocked(topic)) != 0 || n.openGuestSSHDStreamsLocked(topic) != 0) {
		delete(n.idleSince, topic)
		return nil
	}
	claim := &idleStopClaim{preparation: p, generation: p.generation}
	if custody := n.lifecycle; custody != nil && custody.announceIdle != nil {
		record, found, err := custody.store.Read(topic)
		switch {
		case err != nil:
			n.log().Warn("could not read lifecycle evidence for an idle stop", "topic", topic, "error", err)
		case !found || record.LastApplied == nil:
			n.log().Warn("could not report an idle stop without lifecycle evidence", "topic", topic)
		default:
			claim.observedOperationID = record.LastApplied.OperationID
			claim.generation = record.LastApplied.Generation
		}
	}
	p.status = prepStopping
	return claim
}

// finishIdleStop restores or archives only the preparation claim that made the
// manager call. A reset or deletion that replaced it owns the newer state.
// Archive failure leaves the idle stamp standing so the next sweep retries.
//
// Archiving moves a topic's preparation to archived and drops its idle
// stamp. The entry stays: the topic is still this node's to sandbox, and its
// presence is what keeps refusing host terminals in it. A later lifecycle
// restart restores the snapshot before another attachment can launch.
//
// The topic's prepared mark stays too, and deliberately. A mark says the disk
// this topic stands on is a finished preparation (sandbox.PreparedStore), and
// an archive does not touch that disk — it stops the VM and writes the disk to
// the snapshot the restart boots from. Clearing it here would say the opposite
// of what happened, and a daemon restart would then read a preserved topic as
// one whose work was never finished. A recreate clears the mark before building
// a fresh environment and writes it again only after that preparation succeeds.
func (n *Node) finishIdleStop(topicID string, claimed *sandboxPrep, archived bool) bool {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()

	p, ok := n.prep[topicID]
	if !ok || p != claimed || p.status != prepStopping {
		return false
	}
	if !archived {
		p.status = prepReady
		return false
	}
	p.status = prepArchived
	p.vaultCredential = ""
	p.mcpCredential = ""
	p.phase = ""
	p.detail = ""
	p.output = ""
	delete(n.idleSince, topicID)
	return true
}
