package pty

import (
	"errors"
	"fmt"
)

// PrivateTree is the read-only close preview: the processes a close would
// signal. Tree itself remains unfiltered.
func (p *Process) PrivateTree() ([]Proc, error) {
	found, err := p.Tree()
	if err != nil {
		return nil, err
	}
	return private(found)
}

func private(found []Proc) ([]Proc, error) {
	return privateWith(found, readProcessState)
}

// privateWith rereads each captured process and keeps the live ones cleanup
// may signal.
func privateWith(found []Proc, read func(int) Identity) ([]Proc, error) {
	parents := map[int]bool{}
	for _, one := range found {
		parents[one.PPID] = true
	}
	var result []Proc
	for _, one := range found {
		captured := one.Identity
		one.Identity = read(one.PID)
		if one.Identity.Dead {
			continue
		}
		// The native lifetime captured with ancestry is the authority. A PID
		// replacement observed here is not a descendant.
		if captured.Birth == "" || one.Identity.Birth != captured.Birth {
			return nil, &OwnershipError{one.PID, errors.Join(errors.New("process lifetime changed after ancestry capture"), one.Identity.Err)}
		}
		// A confirmed final-thread exit needs no signal. Omit only leaves: an
		// exiting parent stays, because its live descendants are reached through
		// its ancestry.
		if one.Identity.Exiting && !parents[one.PID] {
			continue
		}
		// Caller safety: incomplete identity is never authority to signal a PID.
		if one.Identity.Err != nil {
			return nil, &OwnershipError{one.PID, fmt.Errorf("classify captured process: %w", one.Identity.Err)}
		}
		if one.Identity.Birth == "" || one.Identity.PGID <= 0 {
			return nil, &OwnershipError{one.PID, errors.New("incomplete process lifetime or group")}
		}
		result = append(result, one)
	}
	return result, nil
}
