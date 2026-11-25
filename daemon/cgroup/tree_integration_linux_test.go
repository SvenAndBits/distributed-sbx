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
