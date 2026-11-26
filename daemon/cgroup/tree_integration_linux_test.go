//go:build cgrouptree

package cgroup

import (
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The test executable must be the scope's only process before Open. The make
// target builds it outside the scope so the Go driver cannot cause EBUSY.
func TestDelegatedTree(t *testing.T) {
	root, err := currentRoot()
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	tree := Open(log)
	if tree == nil {
		t.Fatalf("requires a writable delegated cgroup v2 cpu controller; run make cgroup-test: %s", logs.String())
	}
	t.Cleanup(func() {
		if err := tree.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, group := range []struct{ name, weight string }{{"daemon", "10000"}, {"workloads", "100"}} {
		assertFile(t, filepath.Join(root, group.name, "cpu.weight"), group.weight)
	}
	assertMember(t, filepath.Join(root, "daemon", "cgroup.procs"), os.Getpid())
	assertFile(t, "/proc/self/cgroup", "0::"+strings.TrimPrefix(filepath.Join(root, "daemon"), mount))
	info, err := tree.workloads.Stat()
	if err != nil || !info.IsDir() || tree.WorkloadsFD() <= 0 {
		t.Fatalf("workloads descriptor is not an open directory: %v", err)
	}
	second := Open(log)
	if second == nil {
		t.Fatalf("second Open failed from daemon leaf: %s", logs.String())
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Fatalf("successful Open logged a failure: %s", logs.String())
	}

	child := exec.CommandContext(t.Context(), "sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := child.Process.Kill(); err != nil {
			t.Error(err)
		}
		if err := child.Wait(); err == nil {
			t.Error("sleep exited successfully after kill")
		}
	})
	pid := child.Process.Pid
	assertMember(t, filepath.Join(root, "daemon", "cgroup.procs"), pid)
	if err := tree.Adopt(pid); err != nil {
		t.Fatal(err)
	}
	assertMember(t, filepath.Join(root, "workloads", "cgroup.procs"), pid)
	assertFile(t, filepath.Join("/proc", strconv.Itoa(pid), "oom_score_adj"), "500")

	// SetOOMScore must not move PTYs a second time: it also works on a child
	// left in daemon. The child is a real process, not a synthetic proc file.
	if err := write(filepath.Join(root, "daemon", "cgroup.procs"), strconv.Itoa(pid)); err != nil {
		t.Fatal(err)
	}
	if err := tree.SetOOMScore(pid); err != nil {
		t.Fatal(err)
	}
	assertMember(t, filepath.Join(root, "daemon", "cgroup.procs"), pid)
	assertFile(t, filepath.Join("/proc", strconv.Itoa(pid), "oom_score_adj"), "500")

	// A real child cgroup without enabled subtree controllers must take the
	// unprotected path rather than retrying or fabricating CPU files.
	undelegated := filepath.Join(root, "workloads", "undelegated")
	if err := os.Mkdir(undelegated, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(undelegated); err != nil {
			t.Error(err)
		}
	})
	if tree := open(log, undelegated); tree != nil {
		t.Fatal("opened a real cgroup without delegated cpu")
	}
	if text := logs.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, "cpu controller is not delegated") {
		t.Fatalf("expected one missing-controller reason, got %q", text)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != want {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func assertMember(t *testing.T, path string, pid int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Fields(string(data)), strconv.Itoa(pid)) {
		t.Fatalf("PID %d not in %s: %s", pid, path, data)
	}
}

// TestDelegatedTreeLeavesARestartedThreadedRoot is a service restart that left the
// unit's cgroup in place: the new daemon starts in the delegated root, where
// the previous instance had enabled the cpu controller. The kernel makes that
// root a threaded root and its children invalid domains; Open must still move
// the daemon into its leaf and enable the controller.
func TestDelegatedTreeLeavesARestartedThreadedRoot(t *testing.T) {
	root, err := currentRoot()
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	first := Open(log)
	if first == nil {
		t.Fatalf("requires a writable delegated cgroup v2 cpu controller; run make cgroup-test: %s", logs.String())
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// The state systemd leaves for the next instance: its process in the unit
	// root, both children empty, and the controller the previous instance
	// enabled still on. The kernel refuses a move into a root with a
	// populated domain child, so the controller is turned off for the move
	// and back on with the process in the root, which is what makes the root
	// a threaded root.
	for _, step := range []struct{ file, value string }{
		{"cgroup.subtree_control", "-cpu"},
		{"cgroup.procs", strconv.Itoa(os.Getpid())},
		{"cgroup.subtree_control", "+cpu"},
	} {
		if err := write(filepath.Join(root, step.file), step.value); err != nil {
			t.Fatal(err)
		}
	}
	assertFile(t, filepath.Join(root, "cgroup.type"), threadedRoot)
	assertFile(t, filepath.Join(root, "daemon", "cgroup.type"), "domain invalid")

	second := Open(log)
	if second == nil {
		t.Fatalf("Open failed on a restarted threaded root: %s", logs.String())
	}
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, group := range []string{root, filepath.Join(root, "daemon"), filepath.Join(root, "workloads")} {
		assertFile(t, filepath.Join(group, "cgroup.type"), "domain")
	}
	if text := logs.String(); !strings.Contains(text, "threaded root left by an earlier instance") || strings.Contains(text, "level=WARN") {
		t.Fatalf("want the repair logged and no failure, got %q", text)
	}
	assertMember(t, filepath.Join(root, "daemon", "cgroup.procs"), os.Getpid())
	assertFile(t, filepath.Join(root, "workloads", "cpu.weight"), "100")
}
