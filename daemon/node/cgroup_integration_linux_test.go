//go:build cgrouptree

package node_test

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
)

// Run this precompiled executable alone in a delegated systemd scope, not
// beside the Go test driver, which would keep the delegated root populated.
func TestTerminalCgroup(t *testing.T) {
	var logs bytes.Buffer
	tree := cgroup.Open(slog.New(slog.NewTextHandler(&logs, nil)))
	if tree == nil {
		t.Fatalf("requires a delegated cgroup v2 cpu controller; run make cgroup-test: %s", logs.String())
	}
	// Node owns and closes the tree after ending its terminals.
	membership := readCgroupFile(t, "/proc/self/cgroup")
	testTerminalCgroup(t, node.Config{Cgroup: tree}, filepath.Join(filepath.Dir(membership), "workloads"), strconv.Itoa(cgroup.WorkloadOOMScore))
}
