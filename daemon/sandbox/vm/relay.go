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

// GuestGone means the guest side of a connection was already released when
// the operation ran: the SDK no longer knew the connection's handle. Closing
// such a connection has nothing left to release.
type GuestGone struct{ Cause error }

func (e *GuestGone) Error() string { return "guest side already gone: " + e.Cause.Error() }

func (e *GuestGone) Unwrap() error { return e.Cause }

// OnlyGuestGone reports whether err is a failure and every failure it carries,
// through wrapping and errors.Join, is GuestGone. One other failure among them
// makes it false, and so does RemoteCleanupUnknown around a GuestGone: an
// unconfirmed release stays unconfirmed.
func OnlyGuestGone(err error) bool {
	switch e := err.(type) { //nolint:errorlint // each wrapping level is classified itself; errors.As would skip one
	case nil, *RemoteCleanupUnknown:
		return false
	case *GuestGone:
		return true
	case interface{ Unwrap() []error }:
		inner := e.Unwrap()
		for _, each := range inner {
			if !OnlyGuestGone(each) {
				return false
			}
		}
		return len(inner) > 0 // an empty list carries no GuestGone
	case interface{ Unwrap() error }:
		return OnlyGuestGone(e.Unwrap())
	default:
		return false
	}
}

// RelayTarget belongs to one attached VM run, not just a reusable sandbox name.
// Confirm reads guest init's network namespace. Dial repeats that check on both
// sides of connect before making any application bytes available to the caller.
type RelayTarget interface {
	Confirm(context.Context, int) (string, error)
	DialContext(context.Context, string, string) (net.Conn, error)
	Close() error
}
