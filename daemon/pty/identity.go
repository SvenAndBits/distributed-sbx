package pty

import (
	"errors"
	"fmt"
	"syscall"
)

// Identity is a process's native ownership metadata: parent, group, kernel
// lifetime token and scheduling state.
type Identity struct {
	PPID    int
	Stopped bool
	PGID    int
	Birth   string
	Dead    bool
	// TaskDead describes the queried Linux task, not its whole thread group.
	// A zombie leader can still have live workers and descendants.
	TaskDead bool
	// Exiting means the final thread is in kernel teardown. Its ancestry is
	// still valid even though it cannot return to userspace or need a signal.
	Exiting bool
	Err     error
}

// OwnershipError means cleanup could not safely establish a live identity.
type OwnershipError struct {
	PID int
	Err error
}

func (e *OwnershipError) Error() string {
	return fmt.Sprintf("pty: cannot establish ownership of process %d: %v", e.PID, e.Err)
}
func (e *OwnershipError) Unwrap() error { return e.Err }

// signalIdentity never targets a reused PID.
func signalIdentity(one Proc, signal syscall.Signal) error {
	return signalIdentityWith(one, signal, readProcessState)
}

func signalIdentityWith(one Proc, signal syscall.Signal, read func(int) Identity) error {
	now := read(one.PID)
	// An exiting final thread cannot execute more user code, but may still
	// parent live children. Skip its signal without removing its ancestry.
	if now.Dead || now.Exiting {
		return nil
	}
	// Caller validation: a current PID without its captured lifetime is not
	// authority to signal either the captured process or a replacement.
	if one.Identity.Birth == "" {
		return &OwnershipError{one.PID, errors.New("missing captured process lifetime")}
	}
	if now.Birth != "" && now.Birth != one.Identity.Birth {
		return nil
	}
	if now.Err != nil {
		return &OwnershipError{one.PID, fmt.Errorf("revalidate before signal %d (%s): %w", signal, signal, now.Err)}
	}
	// Individual signals follow the captured lifetime across setsid/setpgid:
	// a group change does not relinquish ownership.
	if now.Birth == "" || now.PGID <= 0 {
		return &OwnershipError{one.PID, errors.New("incomplete process lifetime or group during cleanup")}
	}
	if err := syscall.Kill(one.PID, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal process %d: %w", one.PID, err)
	}
	return nil
}
