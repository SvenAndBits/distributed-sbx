package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
)

// fakeGuest is a RootShell that answers one canned result, and records what it
// was asked to run. It stands in for a VM: what crosses this seam is a script and what comes back is three values, and
// the real thing is proved by the sandbox suites against a booted guest.
type fakeGuest struct {
	stdout string
	stderr string
	exit   int
	err    error

	script string
	cwd    string
	env    map[string]string
	homes  int
}

func (g *fakeGuest) Home(context.Context) (string, error) {
	g.homes++

	return "/home/agent", nil
}

func (g *fakeGuest) RunAsRoot(
	_ context.Context, script, cwd string, env map[string]string,
) (string, string, int, error) {
	g.script, g.cwd, g.env = script, cwd, env

	return g.stdout, g.stderr, g.exit, g.err
}

// TestAGuestsSnapshotIsTheWholeVM is the sandboxed source end to end against a
// guest that answers: the verb's own JSON comes back as the reading, whole,
// the guest's system processes included.
func TestAGuestsSnapshotIsTheWholeVM(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	printed, err := json.Marshal(stats.Snapshot{
		At: at, CPUs: 2, Memory: 2 << 30,
		Processes: []stats.Process{
			{PID: 1, PPID: 0, Command: "/sbin/init", Resident: 4 << 20, Started: at.Add(-time.Hour)},
			{PID: 42, PPID: 1, Command: "node server.js", Resident: 64 << 20, Started: at.Add(-time.Minute)},
			{PID: 43, PPID: 42, Command: "env-cleared-child", Started: at},
		},
		Ports: []stats.Port{{Protocol: "tcp", Address: "0.0.0.0", Port: 3000, PID: 42}},
	})
	if err != nil {
		t.Fatalf("marshal the guest's answer: %v", err)
	}

	guest := &fakeGuest{stdout: string(printed)}
	reading, err := (&guestStats{shell: guest}).Sample(t.Context())
	if err != nil {
		t.Fatalf("sampling the guest: %v", err)
	}

	if guest.script != vm.LayerBinary+" stats" {
		t.Errorf("the guest ran %q", guest.script)
	}
	if guest.cwd != "/" || guest.env != nil {
		t.Errorf("the guest ran in %q with env %v", guest.cwd, guest.env)
	}

	if len(reading.Processes) != 3 || len(reading.Ports) != 1 {
		t.Fatalf("the reading has %d processes and %d ports",
			len(reading.Processes), len(reading.Ports))
	}
	if reading.CPUs != 2 || reading.Memory != 2<<30 {
		t.Errorf("the reading says the guest has %d cpus and %d bytes", reading.CPUs, reading.Memory)
	}
}

// A guest listener's working directory is reported relative to the topic's
// clone in the guest — `<guest home>/<base(topic dir)>` — when inside it,
// absolute when outside, and empty when the guest could not read it. The
// guest's home is asked once for the whole stream.
func TestAGuestListenersCwdIsRelativeToTheClone(t *testing.T) {
	t.Parallel()

	printed, err := json.Marshal(stats.Snapshot{
		Ports: []stats.Port{
			{Protocol: "tcp", Address: "0.0.0.0", Port: 3000, PID: 42, Cwd: "/home/agent/pix/modules/backend-api"},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 3001, PID: 43, Cwd: "/home/agent/pix"},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 3002, PID: 44, Cwd: "/home/agent/pixel"},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 3003, PID: 45, Cwd: "/srv"},
			{Protocol: "tcp", Address: "0.0.0.0", Port: 8085, PID: 46, Cwd: "", Container: "mail"},
		},
	})
	if err != nil {
		t.Fatalf("marshal the guest's answer: %v", err)
	}

	guest := &fakeGuest{stdout: string(printed)}
	source := &guestStats{shell: guest, dir: "/Users/op/work/pix"}
	for range 2 {
		reading, err := source.Sample(t.Context())
		if err != nil {
			t.Fatalf("sampling the guest: %v", err)
		}
		for i, want := range []string{"modules/backend-api", ".", "/home/agent/pixel", "/srv", ""} {
			if got := reading.Ports[i].Cwd; got != want {
				t.Errorf("port %d's cwd = %q, want %q", reading.Ports[i].Port, got, want)
			}
		}
		if reading.Ports[4].Container != "mail" {
			t.Errorf("the container name did not cross: %+v", reading.Ports[4])
		}
	}
	if guest.homes != 1 {
		t.Errorf("the guest's home was asked %d times, want once per stream", guest.homes)
	}
}

// TestAGuestWithoutTheVerbSaysTheSandboxPredatesIt is the refusal an operator
// gets from a VM created before this release: its layer is read-only and holds
// a distributed-node with no `stats` verb, so the answer is a sentence about
// recreating the topic rather than a dashboard full of nothing.
func TestAGuestWithoutTheVerbSaysTheSandboxPredatesIt(t *testing.T) {
	t.Parallel()

	for name, complaint := range map[string]struct {
		stderr string
		exit   int
	}{
		// What a real pre-release VM answers: the layer has carried
		// distributed-node since long before this verb, so the binary is
		// there, runs, and refuses the verb.
		"an older binary": {
			stderr: `distributed-node: unknown command "stats" for "distributed-node"` + "\n",
			exit:   1,
		},
		"dash": {stderr: "/bin/sh: 1: " + vm.LayerBinary + ": not found\n", exit: 127},
		"bash": {stderr: "bash: " + vm.LayerBinary + ": No such file or directory\n", exit: 127},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			guest := &fakeGuest{stderr: complaint.stderr, exit: complaint.exit}
			_, err := (&guestStats{shell: guest}).Sample(t.Context())
			if !errors.Is(err, ErrSandboxPredatesStats) {
				t.Fatalf("err = %v, want ErrSandboxPredatesStats", err)
			}
		})
	}
}

// TestAGuestThatFailedForAnotherReasonIsAnError keeps the refusal narrow: a
// verb that ran and failed is not a VM that predates it, and answering both
// with the same sentence would tell an operator to restart a topic that is
// fine.
func TestAGuestThatFailedForAnotherReasonIsAnError(t *testing.T) {
	t.Parallel()

	guest := &fakeGuest{stderr: "cannot read /proc/net/tcp: permission denied\n", exit: 1}
	_, err := (&guestStats{shell: guest}).Sample(t.Context())
	if err == nil || errors.Is(err, ErrSandboxPredatesStats) {
		t.Fatalf("err = %v, want a plain error", err)
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("the error does not carry the guest's reason: %v", err)
	}
}

// TestATopicWithNoPreparationIsNotReady is the refusal at its source: no VM
// record, no reading — and never the host's processes, which belong to
// somebody else entirely.
//
// The sandbox's own sentinel, and its text on its own: an operator reads this
// sentence on the topic dashboard, so the wording names the sandbox.
func TestATopicWithNoPreparationIsNotReady(t *testing.T) {
	t.Parallel()

	n := &Node{prep: map[string]*sandboxPrep{}}
	_, err := n.TopicStats("tpc_gone", "")
	if !errors.Is(err, ErrSandboxNotReady) {
		t.Fatalf("err = %v, want ErrSandboxNotReady", err)
	}
	if err.Error() != "the sandbox for this topic is not ready" {
		t.Errorf("the refusal reads %q", err)
	}
}
