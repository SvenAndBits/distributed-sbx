package pty

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Linux include/linux/sched.h: do_exit sets PF_EXITING before releasing the
// executable and arguments, while /proc can still report state R or S.
const processExiting = 0x00000004

func processStat(pid int) (Identity, error) {
	id, _, err := linuxProcessStat(pid)
	return id, err
}

func processStatWith(pid int, read func() ([]byte, error)) (Identity, error) {
	id, _, err := readLinuxProcessStat(pid, func(string) ([]byte, error) { return read() })
	return id, err
}

// Include only native ownership and scheduling fields, never comm or arguments.
func linuxProcessStat(pid int) (Identity, string, error) {
	return readLinuxProcessStat(pid, os.ReadFile)
}

func readLinuxProcessStat(pid int, read func(string) ([]byte, error)) (Identity, string, error) {
	path := fmt.Sprintf("/proc/%d/stat", pid)
	data, err := read(path)
	if err != nil {
		// /proc stat can open successfully, then report ESRCH from read after
		// the task is reaped. Only this native lookup establishes absence.
		return Identity{Dead: errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)}, "unavailable", fmt.Errorf("read process %d stat: %w", pid, err)
	}
	id, state, err := parseLinuxProcessStat(pid, data)
	if err != nil || (!id.Exiting && !id.Dead) {
		return id, state, err
	}
	// /proc samples thread count before flags. A worker could have been created
	// between those samples, before the leader entered exit. Confirm once after
	// observing PF_EXITING: that leader can no longer create another thread.
	// This consistency check never retries an unstable or unreadable identity.
	data, err = read(path)
	if err != nil {
		return Identity{Dead: errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)}, "unavailable", fmt.Errorf("confirm process %d exit: %w", pid, err)
	}
	after, state, err := parseLinuxProcessStat(pid, data)
	if err != nil {
		return Identity{}, state, err
	}
	if after.Birth != id.Birth {
		return Identity{}, state, errors.New("process lifetime changed during exit confirmation")
	}
	return after, state, nil
}

func parseProcessStat(pid int, data []byte) (Identity, error) {
	id, _, err := parseLinuxProcessStat(pid, data)
	return id, err
}

func parseLinuxProcessStat(pid int, data []byte) (Identity, string, error) {
	at := strings.LastIndex(string(data), ") ")
	if at < 0 {
		return Identity{}, "invalid", errors.New("invalid /proc stat")
	}
	fields := strings.Fields(string(data)[at+2:])
	if len(fields) < 20 {
		return Identity{}, "short", errors.New("short /proc stat")
	}
	group, err := strconv.Atoi(fields[2])
	if err != nil {
		return Identity{}, "invalid group", fmt.Errorf("read process %d group: %w", pid, err)
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return Identity{}, "invalid parent", fmt.Errorf("read process %d parent: %w", pid, err)
	}
	flags, err := strconv.ParseUint(fields[6], 10, 64)
	if err != nil {
		return Identity{}, "invalid flags", fmt.Errorf("read process %d flags: %w", pid, err)
	}
	threads, err := strconv.Atoi(fields[17])
	if err != nil {
		return Identity{}, "invalid threads", fmt.Errorf("read process %d thread count: %w", pid, err)
	}
	// Ownership validation: PF_EXITING proves this task cannot return to
	// userspace; require the last thread too, since an exiting leader may still
	// have live worker threads.
	exiting := flags&processExiting != 0 && threads == 1
	taskDead := fields[0] == "Z" || fields[0] == "X"
	id := Identity{PPID: parent, PGID: group, Birth: fields[19], Stopped: fields[0] == "T" || fields[0] == "t", Dead: taskDead && threads == 1, TaskDead: taskDead, Exiting: exiting}
	state := fmt.Sprintf("pid=%d ppid=%d pgid=%d birth=%s state=%s flags=%s threads=%s", pid, parent, group, id.Birth, fields[0], fields[6], fields[17])
	return id, state, nil
}

func readProcessState(pid int) Identity {
	id, err := processStat(pid)
	id.Err = err
	return id
}
