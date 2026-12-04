//go:build sandboxvm && cgrouptree

package vm

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
)

const cgroupMachineHelper = "DISTRIBUTED_VM_CGROUP_TEST_MACHINE"

func TestMain(m *testing.M) {
	if os.Getenv(cgroupMachineHelper) == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func startCgroupMachine(t *testing.T, name string) int {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := &exec.Cmd{
		Path: self,
		Args: []string{"msb", "machine", "--name", name},
		Env:  append(os.Environ(), cgroupMachineHelper+"=1"),
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stdin.Close(); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	return cmd.Process.Pid
}

// The runtime is inaccessible without a hypervisor; the existing lifecycle
// fixture supplies boot and connect, while discovery and adoption use real
// processes and a real delegated cgroup. Smoke covers the actual VM boundary.
func TestManagerAdoptsMachine(t *testing.T) {
	tree := cgroup.Open(slog.Default())
	if tree == nil {
		t.Fatal("requires a fresh delegated Linux cgroup: precompile this test binary, then run it with systemd-run --user --scope -p Delegate=yes")
	}
	t.Cleanup(func() {
		if err := tree.Close(); err != nil {
			t.Error(err)
		}
	})

	const topic = "tpc_cgroupadoption"
	name, _ := resourceNames(t, topic)
	pid := startCgroupMachine(t, name)
	selfGroup, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	var daemonPath string
	for line := range strings.SplitSeq(string(selfGroup), "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			daemonPath = filepath.Join("/sys/fs/cgroup", path)
		}
	}
	if filepath.Base(daemonPath) != "daemon" {
		t.Fatalf("test driver is not in daemon leaf: %s", selfGroup)
	}
	assertAdopted := func() {
		t.Helper()
		procs, err := os.ReadFile(filepath.Join(filepath.Dir(daemonPath), "workloads", "cgroup.procs"))
		if err != nil || !slices.Contains(strings.Fields(string(procs)), strconv.Itoa(pid)) {
			t.Fatalf("machine PID %d missing from workloads: %q, %v", pid, procs, err)
		}
		score, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "oom_score_adj"))
		if err != nil || strings.TrimSpace(string(score)) != strconv.Itoa(cgroup.WorkloadOOMScore) {
			t.Fatalf("OOM score = %q, %v", score, err)
		}
	}
	manager, runtime := fakeManager(t)
	manager.UseCgroup(tree)
	createFake(t, manager, topic)
	assertAdopted()

	// Simulate a surviving VM still in the daemon group when a fresh manager
	// reconnects. Prove the precondition so the boot cannot satisfy this check.
	if err := os.WriteFile(filepath.Join(daemonPath, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
	if err != nil || string(before) != string(selfGroup) {
		t.Fatalf("reattach precondition: %q, %v; want %q", before, err, selfGroup)
	}
	restarted := managerOn(t, runtime)
	restarted.UseCgroup(tree)
	if _, err := restarted.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertAdopted()

	// A missing machine must be diagnosed without changing boot success.
	var logs bytes.Buffer
	manager.log = slog.New(slog.NewTextHandler(&logs, nil))
	missing := "tpc_cgroupmissing"
	createFake(t, manager, missing)
	if !strings.Contains(logs.String(), "not found in /proc") {
		t.Fatalf("missing PID not diagnosed: %s", &logs)
	}
	// Empty and remove this test's workloads directory so adoption encounters a
	// real filesystem error. Neither boot nor reattachment may fail with it.
	workloads := filepath.Join(filepath.Dir(daemonPath), "workloads")
	if err := os.WriteFile(filepath.Join(daemonPath, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(workloads); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	const errorTopic = "tpc_cgrouperror"
	errorName, _ := resourceNames(t, errorTopic)
	startCgroupMachine(t, errorName)
	createFake(t, manager, errorTopic)
	if !strings.Contains(logs.String(), errorName) || !strings.Contains(logs.String(), "workloads/cgroup.procs") {
		t.Fatalf("adoption failure not diagnosed: %s", &logs)
	}
	reattached := managerOn(t, runtime)
	reattached.UseCgroup(tree)
	reattached.log = manager.log
	logs.Reset()
	if _, err := reattached.Reconcile(t.Context()); err != nil {
		t.Fatalf("adoption failure prevented reattachment: %v", err)
	}
	if !strings.Contains(logs.String(), name) || !strings.Contains(logs.String(), "workloads/cgroup.procs") {
		t.Fatalf("reattachment adoption failure not diagnosed: %s", &logs)
	}
}
