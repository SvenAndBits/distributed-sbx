package node

import (
	"context"
	"errors"
	"fmt"
)

// SandboxReap is what one startup reap did, in the three answers it can give
// about a topic's resources: kept, taken away, or not decided at all.
//
// The reap logs each of those for the operator as it makes them; this is the
// same thing in a shape a caller can act on and a test can assert, because
// "nothing was deleted" and "nothing needed deleting" are the two outcomes
// most worth telling apart and a test that could only read log lines could not
// hold the difference.
type SandboxReap struct {
	// Reaped are the topics whose sandbox and snapshot were removed: they were
	// on this machine, and the hub no longer has them.
	Reaped []string
	// Kept are the topics the hub still claims. Their resources were not
	// touched.
	Kept []string
	// Undecided, when set, is why no claim could be established, and it means
	// nothing was deleted — not one resource, not the ones that looked obvious.
	// An unreachable hub, a hub that erred, a machine whose runtime could not
	// be listed: every one of them lands here.
	Undecided string
}

// ReapUnclaimedSandboxes removes the sandboxes and snapshots on this machine
// that belong to topics the hub no longer has — SBX-19's startup reap, and the
// only thing besides `distributed-node reset` that deletes a VM the operator
// did not ask about.
//
// It runs once per process, but not early: the tunnel it waits for comes up
// after the API is serving, so the hub can have accepted a lifecycle command
// or the operator can have deleted a topic in between. A topic reaped here can
// therefore have a live preparation, which is why it lets go through the same
// sequence a forget errand does (Node.forgetTopic).
//
// # What a claim is
//
// It is the hub's answer about the topics this machine holds resources for —
// which of them still exist — asked for over the tunnel, and nothing else. The
// node was the obvious place to look and is the wrong one: the node persists
// no topic list at all. What
// it does keep — prepared marks, project overlays, its own credential —
// describes disks and projects rather than membership, and each one is absent
// at some moment in a topic's healthy life. A preparation
// running right now has a VM and no mark; a topic mid-restore has a snapshot
// and no mark (ReconcileSandboxes); an overlay is per project and says nothing
// about which topics exist. A reap keyed on any of them deletes live work.
// The resources themselves cannot be the claim either — that is circular, and
// it is exactly why startup used to reap nothing.
//
// So the hub is asked. It owns topics, a forget is how a topic dies, and a
// topic missing from its answer is a topic that was deleted while this node
// was away — the case the requirement is about. Which topics it is asked
// about, and why that is not the same as asking what this node owns, is the
// next section.
//
// # Why the question is about the topics, not about this node
//
// The obvious endpoint is "which topics do I have", and it is the one that
// wipes machines. A node re-enrolls whenever its credential is refused or
// belongs to a different hub URL and there is an enrollment token to fall back
// on (hublink.Link.connect), and a token enrollment always mints a brand-new
// node id — store.enrollNew never reuses a row. So the node comes back as a
// stranger, and a stranger truthfully has no topics.
//
// The dangerous part is that the operator's topics may be perfectly alive
// under the previous id. Moving a hub to a new hostname or port does it: the
// credential is for the old URL, so it is discarded, the node enrolls afresh,
// and its predecessor's topics — with the VMs on this very disk — go on
// existing in the hub's list. "Which topics do I have" answers `none` to that
// node, honestly, and reaping on it destroys work the operator can still see.
//
// So the reap asks about the ids it found instead: does this topic still
// exist, anywhere on this hub? That answer does not depend on who is asking,
// which is what makes it safe to act on. A hub that was reinstalled, or that
// forgot this node and cascaded its topics away (store.ForgetNode), answers
// that they are gone — and they are, so they are reaped. A hub that still has
// them says so, whoever asks, and they are kept.
//
// Deliberately not "on the asking node", and deliberately not "an empty answer
// against a non-empty machine is undecided". The second would refuse the
// legitimate case where the operator really did delete every topic on the
// node, and those resources would then be stranded forever — which is the bug
// this feature is fixing.
//
// # What happens when it cannot tell
//
// It reaps nothing, and says so. There is no partial verdict here: an
// unreachable hub, an erroring hub, a runtime whose inventory will not list —
// every one of them returns with Undecided set and not a single delete
// attempted. The failure this is designed against is deleting a live
// operator's work because a tunnel was slow, and the shape that prevents it is
// that deletion needs a positive statement from the authority, never the
// absence of one. `distributed-node reset` remains the authoritative full
// reap for a machine that needs clearing regardless.
//
// # Why the machine is listed before the hub is asked
//
// The order is the whole of the race argument. A topic's hub row exists before
// its VM does — the hub creates the topic and then sends the lifecycle
// command that prepares it — so a resource in a listing taken at time T belongs to a topic
// whose row existed before T. Asking the hub after T therefore gets an answer
// strictly newer than the resource, and a topic missing from it is missing
// because it was forgotten, not because it had not been created yet. Reversing
// the two would open exactly the window that deletes a topic created moments
// ago.
func (n *Node) ReapUnclaimedSandboxes(ctx context.Context) (SandboxReap, error) {
	// Both of these are the exported method's own contract rather than paths
	// the daemon takes: it wires a manager and a claim source together, under
	// the same two conditions, or neither (main.go serve). They are here
	// because this is what a node without one of them must do if it is ever
	// asked — keep everything — and because that is the property the suite
	// pins, not because something reaches them today.
	manager, _, sentinels, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return SandboxReap{}, nil
	}

	claims := n.sandboxClaims()
	if claims == nil {
		reap := SandboxReap{Undecided: "this node has no hub to ask which topics still exist"}
		n.log().Info("no sandbox resources were reaped", "reason", reap.Undecided)

		return reap, nil
	}

	owned, err := manager.Inventory(ctx)
	if err != nil {
		reap := SandboxReap{Undecided: "this machine's sandbox resources could not be listed"}
		n.log().Warn("no sandbox resources were reaped", "reason", reap.Undecided, "error", err)

		return reap, fmt.Errorf("listing this machine's sandbox resources: %w", err)
	}
	if len(owned) == 0 {
		return SandboxReap{}, nil
	}

	// Asked about exactly what is on the disk, after it has been enumerated.
	// The order is the race argument below; the ids are what makes the answer
	// independent of who this node is now.
	found := make([]string, 0, len(owned))
	for _, entry := range owned {
		found = append(found, entry.Topic)
	}

	surviving, err := claims(ctx, found)
	if err != nil {
		reap := SandboxReap{Undecided: "the hub did not say which of this machine's topics still exist"}
		n.log().Warn("no sandbox resources were reaped", "reason", reap.Undecided, "error", err)

		return reap, fmt.Errorf("asking the hub which of this machine's topics still exist: %w", err)
	}

	holds := make(map[string]bool, len(surviving))
	for _, topic := range surviving {
		holds[topic] = true
	}

	reap := SandboxReap{Reaped: []string{}, Kept: []string{}}
	var stranded []error
	for _, entry := range owned {
		if holds[entry.Topic] {
			reap.Kept = append(reap.Kept, entry.Topic)
			continue
		}

		// The same order a forget errand takes: let go of the topic's live
		// work first, then take the resources away. Reversed, a terminal could
		// still be running in a VM that is already being deleted.
		//
		//nolint:contextcheck // it takes no context on purpose: it ends the
		// topic's processes and waits for them to be reaped, which a caller
		// giving up must not cut short — the same reason ForgetTopic's errand
		// path does not thread one either.
		if err := n.forgetTopic(entry.Topic); err != nil {
			stranded = append(stranded, fmt.Errorf("end topic %s processes: %w", entry.Topic, err))
			continue
		}
		if err := n.cleanupSandbox(ctx, entry.Topic, entry.Generation, manager, sentinels); err != nil {
			stranded = append(stranded, fmt.Errorf("%v: %w", entry.Identities(), err))

			continue
		}
		// Nothing claims this topic, so nothing claims the project images it
		// built either; one no other topic wants leaves the runtime's cache.
		n.releaseBuiltImages(ctx, entry.Topic, manager)
		reap.Reaped = append(reap.Reaped, entry.Topic)
		n.log().Info("removed sandbox resources not owned by any topic",
			"topic", entry.Topic, "resources", entry.Identities())
	}

	if len(stranded) > 0 {
		return reap, fmt.Errorf("these sandbox resources are still on this machine: %w",
			errors.Join(stranded...))
	}

	return reap, nil
}
