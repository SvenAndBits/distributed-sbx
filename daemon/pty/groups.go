package pty

import (
	"errors"
	"fmt"
	"syscall"
)

func signalRootGroup(root Proc, signal syscall.Signal) error {
	if root.Identity.Birth == "" {
		return nil
	}
	current := readProcessState(root.PID)
	if current.Birth != "" && current.Birth != root.Identity.Birth {
		return &OwnershipError{root.PID, errors.New("root lifetime changed before process-group signal")}
	}
	if current.Dead && current.Birth == "" {
		return nil
	}
	if current.Err != nil {
		return &OwnershipError{root.PID, current.Err}
	}
	if current.PGID != root.PID {
		return &OwnershipError{root.PID, errors.New("terminal root no longer leads its process group")}
	}
	if err := syscall.Kill(-root.PID, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %d (%s) terminal process group %d: %w", signal, signal, root.PID, err)
	}
	return nil
}

func resumeEnding(captured []Proc) error {
	var groupErr error
	if len(captured) > 0 {
		groupErr = signalRootGroup(captured[0], syscall.SIGCONT)
	}
	return errors.Join(groupErr, resume(captured))
}

func resumeFrozen(held map[int]Proc, root int) error {
	return resumeEnding(collected(held, root))
}
