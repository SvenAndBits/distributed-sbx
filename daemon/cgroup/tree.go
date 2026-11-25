// Package cgroup separates the node daemon from its workloads on Linux:
// terminal processes and sandbox VMs.
// Membership is a scheduling policy, never a process-cleanup ownership signal.
package cgroup

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

const (
	// DaemonWeight protects the node from CPU contention with its workloads.
	DaemonWeight = 10000
	// WorkloadsWeight is the shared workload group's relative CPU weight.
	WorkloadsWeight = 100
	// WorkloadOOMScore makes workloads preferable OOM victims to either daemon.
	WorkloadOOMScore = 500
)

// Tree owns an open workloads directory; it never removes or kills cgroups.
type Tree struct {
	workloads *os.File
}

// WorkloadsFD is the directory descriptor used for CLONE_INTO_CGROUP.
// The descriptor remains valid until Close.
func (t *Tree) WorkloadsFD() int { return int(t.workloads.Fd()) }

// Adopt moves an existing host process, such as a sandbox VM, into workloads
// and raises its OOM score. PTY children born there use SetOOMScore instead.
func (t *Tree) Adopt(pid int) error {
	if err := write(filepath.Join(t.workloads.Name(), "cgroup.procs"), strconv.Itoa(pid)); err != nil {
		return err
	}
	return t.SetOOMScore(pid)
}

// SetOOMScore raises a process's OOM score without changing its cgroup.
func (t *Tree) SetOOMScore(pid int) error {
	return write(filepath.Join("/proc", strconv.Itoa(pid), "oom_score_adj"), strconv.Itoa(WorkloadOOMScore))
}

// Close releases the descriptor without changing running processes or groups.
func (t *Tree) Close() error {
	if err := t.workloads.Close(); err != nil {
		return fmt.Errorf("close workloads cgroup directory: %w", err)
	}
	return nil
}

func write(path, value string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	_, writeErr := f.WriteString(value)
	closeErr := f.Close()
	if writeErr != nil {
		return fmt.Errorf("write %s: %w", path, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close %s: %w", path, closeErr)
	}
	return nil
}
