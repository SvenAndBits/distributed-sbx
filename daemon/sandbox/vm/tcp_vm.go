//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// tcpConn is one TCP connection opened from inside a topic's guest, held by a
// relay lease. The runtime carries it and bounds both directions; this adds the
// lease's bookkeeping: one release notification and a remembered outcome.
// The SDK owns the native release and lets Abort interrupt Close's drain.
// Close or Abort must always be called, or the runtime's handle leaks.
type tcpConn struct {
	conn      guestTCPConn
	once      sync.Once
	closeErr  error
	onClose   func()
	relayDone <-chan struct{}
}

type guestTCPConn interface {
	net.Conn
	CloseWrite() error
	Abort() error
}

// dialGuestTCP opens a connection from inside the VM to address, which the
// guest resolves. ctx bounds the dial only.
func dialGuestTCP(ctx context.Context, sb attachedSandbox, address string) (*tcpConn, error) {
	host, service, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("guest TCP destination: %w", err)
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil || port == 0 {
		return nil, fmt.Errorf("invalid guest TCP port in %q", address)
	}
	vm, err := sdkSandbox(sb)
	if err != nil {
		return nil, err
	}
	conn, err := vm.DialTCP(ctx, host, uint16(port))
	if err != nil {
		return nil, fmt.Errorf("opening guest TCP: %w", err)
	}
	return &tcpConn{conn: conn}, nil
}

// Close closes the connection in order: what was written reaches the
// destination before the guest releases the socket. It is the close a relay's
// caller asks for when it is done with the connection.
func (c *tcpConn) Close() error { return c.release(c.conn.Close) }

// Abort discards unwritten bytes and resets the destination. Lifecycle
// teardown uses it, and so does a cancelled relay request: neither waits on a
// peer to drain.
func (c *tcpConn) Abort() error {
	// Signal the SDK before joining the wrapper's once: Close may still be
	// draining. The SDK owns the single native release for both calls.
	err := c.conn.Abort()
	return c.release(func() error { return err })
}

// release waits for the first close and notifies the target once. An Abort
// joining a draining Close cannot publish its outcome or remove the target's
// connection before Close finishes. A guest that did not
// confirm the socket's release in time is RemoteCleanupUnknown, which the
// lifecycle logs rather than fails on.
func (c *tcpConn) release(close func() error) error {
	c.once.Do(func() {
		err := close()
		if errors.Is(err, microsandbox.ErrTCPCleanupUnknown) {
			err = &RemoteCleanupUnknown{Cause: err}
		}
		c.closeErr = err
		if c.onClose != nil {
			c.onClose()
		}
	})
	return c.closeErr
}

func (c *tcpConn) Read(p []byte) (int, error) {
	n, err := c.conn.Read(p)
	// The pinned SDK reports end of stream on a connection whose native handle
	// was already released as an unknown handle (ErrInvalidHandle): the
	// connection is gone, which its owner's close must not count as a failure.
	if microsandbox.IsKind(err, microsandbox.ErrInvalidHandle) {
		err = &GuestGone{Cause: err}
	}
	return n, c.relayError(err)
}

func (c *tcpConn) Write(p []byte) (int, error) {
	n, err := c.conn.Write(p)
	return n, c.relayError(err)
}

func (c *tcpConn) relayError(err error) error {
	// Lifecycle teardown may surface as EOF or a runtime transport error. Keep
	// the closed-run identity so the HTTP relay reports VM unavailability.
	if err != nil {
		select {
		case <-c.relayDone:
			return errors.Join(net.ErrClosed, err)
		default:
		}
	}
	return err
}
func (c *tcpConn) CloseWrite() error                  { return c.conn.CloseWrite() }
func (c *tcpConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *tcpConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *tcpConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *tcpConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *tcpConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
