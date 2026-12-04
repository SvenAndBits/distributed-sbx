package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
)

// TestTheStatsVerbPrintsOneSnapshot is the guest's entry point, exercised the
// way the node will read it: run the verb, decode its stdout as a snapshot, and
// find in it a process and a socket this test knows are there.
//
// The round trip is the point. The node runs this command inside a topic's VM
// over a shell and has nothing but the bytes on stdout, so a snapshot that
// samples correctly and prints something the other side cannot decode is a
// working sampler and a broken feature.
func TestTheStatsVerbPrintsOneSnapshot(t *testing.T) {
	t.Parallel()

	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	_, service, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("split %s: %v", listener.Addr(), err)
	}
	port, err := strconv.Atoi(service)
	if err != nil {
		t.Fatalf("the listener's port %q is not a number: %v", service, err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := run(t.Context(), []string{"stats"}, stdout, stderr); err != nil {
		t.Fatalf("distributed-node stats: %v\n%s", err, stderr)
	}

	var snap stats.Snapshot
	if err := json.Unmarshal(stdout.Bytes(), &snap); err != nil {
		t.Fatalf("the verb's output is not a snapshot: %v\n%s", err, stdout)
	}

	if snap.CPUs < 1 || snap.Memory <= 0 {
		t.Errorf("the snapshot describes a machine with %d processors and %d bytes",
			snap.CPUs, snap.Memory)
	}
	if snap.At.IsZero() {
		t.Error("the snapshot does not say when it was taken")
	}

	mine := false
	for _, one := range snap.Processes {
		if one.PID == os.Getpid() {
			mine = true
		}
	}
	if !mine {
		t.Errorf("the snapshot has %d processes and this test process, pid %d, is not among them",
			len(snap.Processes), os.Getpid())
	}

	// The verb asks about every pid on the machine, which is what it does in a
	// guest — so this test's own listener has to be in the answer.
	here, err := os.Getwd()
	if err != nil {
		t.Fatalf("this process's working directory: %v", err)
	}
	// The kernel reports it resolved.
	here, err = filepath.EvalSymlinks(here)
	if err != nil {
		t.Fatalf("resolving this process's working directory: %v", err)
	}
	want := stats.Port{Protocol: "tcp", Address: "127.0.0.1", Port: port, PID: os.Getpid(), Cwd: here}
	for _, one := range snap.Ports {
		if one == want {
			return
		}
	}

	t.Errorf("the listener %+v is not among the %d sockets in the snapshot", want, len(snap.Ports))
}
