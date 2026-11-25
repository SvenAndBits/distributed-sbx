package pty

import (
	"fmt"
	"os"
	"strconv"
)

func stoppedState(one Proc) (bool, error) {
	current := readProcessState(one.PID)
	if current.Dead || (current.Birth != "" && current.Birth != one.Identity.Birth) {
		return true, nil
	}
	if current.Err != nil {
		return false, current.Err
	}
	// A zombie leader cannot fork, but its workers still can. Verify their
	// individual stop states rather than accepting the leader as whole-process
	// death or waiting for that already-dead task to acknowledge STOP.
	if !current.Stopped && !current.TaskDead {
		return false, nil
	}
	path := fmt.Sprintf("/proc/%d/task", one.PID)
	before, err := os.ReadDir(path)
	if err != nil {
		return false, fmt.Errorf("read process %d threads: %w", one.PID, err)
	}
	// Linux exposes TASK_STOPPED per task, not an acknowledgment for the whole
	// thread group. A leader in T does not prove its other threads cannot fork.
	for _, entry := range before {
		tid, err := strconv.Atoi(entry.Name())
		if err != nil {
			return false, fmt.Errorf("read process %d thread ID: %w", one.PID, err)
		}
		thread := readProcessState(tid)
		if thread.Dead || thread.TaskDead {
			continue
		}
		if thread.Err != nil {
			return false, thread.Err
		}
		if !thread.Stopped {
			return false, nil
		}
	}
	after, err := os.ReadDir(path)
	if err != nil {
		return false, fmt.Errorf("confirm process %d threads: %w", one.PID, err)
	}
	if len(before) != len(after) {
		return false, nil
	}
	for at, entry := range before {
		if entry.Name() != after[at].Name() {
			return false, nil
		}
	}
	return true, nil
}
