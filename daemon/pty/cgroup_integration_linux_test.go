//go:build cgrouptree

package pty_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
)

func TestPTYChildBornInCgroup(t *testing.T) {
	var logs bytes.Buffer
	tree := cgroup.Open(slog.New(slog.NewTextHandler(&logs, nil)))
	if tree == nil {
		t.Fatalf("requires a delegated cgroup v2 cpu controller; run make cgroup-test: %s", logs.String())
	}
	t.Cleanup(func() {
		if err := tree.Close(); err != nil {
			t.Error(err)
		}
	})
	parent, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(strings.TrimSpace(string(parent))), "workloads")
	// The child's first userspace command records its own membership before
	// waiting on input. A later move by the parent cannot satisfy this check.
	live, attached, err := pty.StartAttached(pty.Spec{
		Argv:     []string{"bash", "--noprofile", "--norc", "-c", `IFS= read -r membership </proc/self/cgroup; printf '__born__%s\n' "$membership"; read -r _`},
		CgroupFD: tree.WorkloadsFD(), Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := live.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(attached.Detach)
	newDrain(attached).waitFor(t, "__born__"+want+"\r\n")
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", live.PID()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != want {
		t.Fatalf("child membership = %q, want %q", data, want)
	}
}
