package pty

import (
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// Darwin's sys/proc.h defines SZOMB as 5.
const processZombie = 5

// Darwin's sys/proc.h defines SSTOP as 4.
const processStopped = 4

func processInfo(pid int) (*unix.KinfoProc, error) {
	// The slice API distinguishes an exited PID (zero records) from a failed
	// metadata read; SysctlKinfoProc instead reports EIO for that normal exit.
	info, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil {
		return nil, fmt.Errorf("read process %d: %w", pid, err)
	}
	if len(info) == 0 {
		return nil, syscall.ESRCH
	}
	return &info[0], nil
}

func readProcessState(pid int) Identity {
	info, err := processInfo(pid)
	if err != nil {
		return Identity{Dead: errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.ENOENT), Err: err}
	}
	return identityFromProcessInfo(info)
}

func identityFromProcessInfo(info *unix.KinfoProc) Identity {
	return Identity{PPID: int(info.Eproc.Ppid), PGID: int(info.Eproc.Pgid), Birth: fmt.Sprintf("%d:%d", info.Proc.P_starttime.Sec, info.Proc.P_starttime.Usec), Stopped: info.Proc.P_stat == processStopped, Dead: info.Proc.P_stat == processZombie}
}
