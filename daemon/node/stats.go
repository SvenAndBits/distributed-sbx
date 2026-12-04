package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
)

// ErrSandboxPredatesStats refuses a topic whose VM is running a
// layer from before this release: the /opt/distributed layer is attached when
// the VM boots and is read-only while it runs, so the guest's copy of
// distributed-node is whichever one the node had then — and one without the
// `stats` verb cannot grow it. A restart attaches the layer this node ships.
//
// Such a VM is not a guest with nothing at that path: the layer has carried
// distributed-node since guest reporting needed it, so the older binary is
// there, runs, and refuses the verb it has never heard of.
//
// A named refusal rather than an empty snapshot, because a dashboard drawing
// zero processes for a VM full of them is a lie the operator has no way to
// see through.
var ErrSandboxPredatesStats = errors.New(
	"this sandbox predates live stats; restart the topic to see them",
)

// StatsSource is one topic's stats. Each call is one reading and holds no
// reading: rates are the caller's, computed from two readings, so a source can
// be made per request and dropped with it.
//
// A reading is one sample already narrowed to a topic — the processes and
// listening sockets that are the topic's, and the machine they run on.
type StatsSource interface {
	Sample(ctx context.Context) (stats.Snapshot, error)
}

// TopicStats answers the source that reads a topic's stats: the topic's VM.
// A topic whose VM is not running is refused; this host's processes are
// somebody else's.
//
// dir is the topic's directory on this node, as the hub records it: a
// listening port's working directory is reported relative to the clone of it
// in the guest. Empty leaves every working directory absolute.
func (n *Node) TopicStats(topicID, dir string) (StatsSource, error) {
	n.prepMu.Lock()
	preparation := n.prep[topicID]
	n.prepMu.Unlock()
	if preparation == nil {
		return nil, ErrSandboxNotReady
	}

	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return nil, ErrSandboxNotReady
	}
	shell, ready := manager.GuestRootShell(topicID, preparation.generation)
	if !ready {
		return nil, ErrSandboxNotReady
	}

	return &guestStats{shell: shell, dir: dir}, nil
}

// RootShell runs one shell script inside a topic's VM as the guest's
// root. The real implementation is the sandbox-tagged daemon/sandbox/vm.Shell.
type RootShell interface {
	// Home is the guest user's home directory, as the guest's own login
	// environment has it.
	Home(ctx context.Context) (string, error)

	// RunAsRoot is guestshell.Shell.Run as the guest's root.
	RunAsRoot(ctx context.Context, script, cwd string, env map[string]string) (stdout, stderr string, exit int, err error)
}

// relativeCwds reports each port's working directory relative to dir when it
// is inside it — "." for dir itself — and leaves it as it is otherwise. An
// empty cwd, one that could not be read, stays empty.
func relativeCwds(ports []stats.Port, dir string) []stats.Port {
	if dir == "" {
		return ports
	}
	for i, one := range ports {
		if one.Cwd == "" {
			continue
		}
		if rel, inside := under(dir, one.Cwd); inside {
			ports[i].Cwd = filepath.ToSlash(rel)
		}
	}

	return ports
}

// guestStats reads a topic's VM from inside it, by running this
// binary's own `stats` verb on the guest's copy and reading the snapshot it
// prints.
//
// The whole guest, not a tree in it: a VM is the topic. A container's
// published port and a daemon nothing started as a child of the harness are
// as much the topic's as its shell is, which is exactly what a tree walk would
// leave out.
//
// dir is the topic's host directory; the guest's clone of it is
// `<guest home>/<base(dir)>`, the mapping rehomed uses, and home is asked of
// the guest once per source — once per stream.
type guestStats struct {
	shell RootShell
	dir   string
	clone string
}

// Sample runs the verb in the guest and parses what it printed.
//
// The verb prints one snapshot and exits zero, or it did not run: it reads the
// guest's own /proc and has nothing to fail at. So a non-zero exit is one of
// two things — a layer that cannot answer the verb, which is a VM created
// before this release and is the named refusal above, or something this cannot
// explain, which is an error and not an empty dashboard.
//
// One exec per watcher per interval, and they are not coalesced: two operators
// watching one topic are two execs every two seconds. Deliberate — a shared
// sampler would need a lifetime, a subscriber set and a decision about what a
// late joiner sees, which is state for a number that is stale in two seconds
// anyway, and nothing in the hub opens more than the selected topic's stream.
//
// A stream is not activity. SBX-17's idle sweep counts live terminals, and a
// watcher is not one — so a topic nobody is working in stops
// and snapshots under an open dashboard, the exec then fails, and the stream
// ends. The client's retry gets the not-running refusal, which is the truth
// about that topic. Keeping a VM alive because somebody left a tab open is the
// behaviour the idle stop exists to prevent.
func (g *guestStats) Sample(ctx context.Context) (stats.Snapshot, error) {
	if g.dir != "" && g.clone == "" {
		home, err := g.shell.Home(ctx)
		if err != nil {
			return stats.Snapshot{}, fmt.Errorf("asking the guest for its home: %w", err)
		}
		g.clone = path.Join(home, filepath.Base(g.dir))
	}

	// Root, because docker-proxy and every other root-owned listener is
	// otherwise invisible to the image's user. The verb only reads, and it
	// lives on the read-only layer the guest's user cannot replace.
	stdout, stderr, exit, err := g.shell.RunAsRoot(ctx, vm.LayerBinary+" stats", "/", nil)
	if err != nil {
		return stats.Snapshot{}, fmt.Errorf("running stats in the guest: %w", err)
	}
	if exit != 0 {
		if cannotAnswerTheVerb(stdout, stderr) {
			return stats.Snapshot{}, ErrSandboxPredatesStats
		}

		return stats.Snapshot{}, fmt.Errorf(
			"stats in the guest exited %d: %s", exit, strings.TrimSpace(stderr),
		)
	}

	var snap stats.Snapshot
	if err := json.Unmarshal([]byte(stdout), &snap); err != nil {
		return stats.Snapshot{}, fmt.Errorf("reading the guest's snapshot: %w", err)
	}

	snap.Ports = relativeCwds(snap.Ports, g.clone)
	return snap, nil
}

// cannotAnswerTheVerb says whether the guest's complaint is that the verb is
// not to be had — in either of the two ways an older layer says it.
//
// The ordinary one is our own binary: the layer has carried distributed-node
// since long before the `stats` verb, so an older VM runs it and it refuses
// with cobra's `unknown command "stats"` on stderr and exit 1. The other is
// the guest's /bin/sh finding nothing at the path at all, which no shipped
// layer should produce but which is the same answer to the operator — dash
// says "not found", bash says "No such file or directory".
//
// Matched on the wording rather than on a status, because neither status
// distinguishes anything: 1 and 127 are both what a verb that ran and failed
// may exit with. Every wording is required to name the thing it could not
// find — the binary's path, or the verb — so a snapshot that happened to
// contain one of these words in a command line cannot be mistaken for one.
func cannotAnswerTheVerb(stdout, stderr string) bool {
	said := stdout + "\n" + stderr
	if strings.Contains(said, `unknown command "stats"`) {
		return true
	}
	if !strings.Contains(said, vm.LayerBinary) {
		return false
	}

	return strings.Contains(said, "not found") ||
		strings.Contains(said, "No such file or directory")
}
