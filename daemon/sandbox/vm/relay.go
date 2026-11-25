package vm

import (
	"context"
	"fmt"
	"net"
)

// RemoteCleanupUnknown means no terminal guest acknowledgment was observed.
// Local transport disposal is not evidence that the remote socket was released.
type RemoteCleanupUnknown struct{ Cause error }

func (e *RemoteCleanupUnknown) Error() string {
	return fmt.Sprintf("guest TCP remote cleanup UNKNOWN: %v", e.Cause)
}

func (e *RemoteCleanupUnknown) Unwrap() error { return e.Cause }

// RelayTarget belongs to one attached VM run, not just a reusable sandbox name.
// Confirm reads guest init's network namespace. Dial repeats that check on both
// sides of connect before making any application bytes available to the caller.
type RelayTarget interface {
	Confirm(context.Context, int) (string, error)
	DialContext(context.Context, string, string) (net.Conn, error)
	Close() error
}
