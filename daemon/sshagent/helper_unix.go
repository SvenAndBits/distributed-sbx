//go:build linux || darwin

package sshagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Run serves the effective user's protected runtime directory. The provisioner
// creates its parent for the resolved image user; neither HOME nor a PID file is
// trusted. Announcement is metadata only. No stdin or diagnostic payload channel
// is involved. A live predecessor is refused, never killed or unlinked.
func Run(ctx context.Context, dir string, announcement io.Writer) (result error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("creating agent runtime directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("checking agent runtime directory: %w", err)
	}
	// Defend on-disk singleton ownership against symlinks/other users.
	if !info.IsDir() || info.Mode().Perm() != 0o700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("agent runtime directory must be owned by effective user with mode 0700")
	}
	fd, err := unix.Open(filepath.Join(dir, "agent.lock"), unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("opening agent singleton lock: %w", err)
	}
	lock := os.NewFile(uintptr(fd), "agent.lock")
	defer func() { result = errors.Join(result, lock.Close()) }()
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("agent singleton occupied: %w", err)
	}
	path := filepath.Join(dir, SocketName)
	if stale, err := os.Lstat(path); err == nil {
		// Only an owned socket is stale; never delete a caller's regular file.
		if stale.Mode()&os.ModeSocket == 0 || stale.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return errors.New("agent path is not an owned socket")
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("removing stale agent socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("checking stale agent socket: %w", err)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return transportError(err)
	}
	defer func() { result = errors.Join(result, closeSocket(listener)) }()
	if err := listener.SetDeadline(time.Now().Add(HandshakeTimeout)); err != nil {
		return transportError(err)
	}
	stopAccept := context.AfterFunc(ctx, func() {
		if err := closeSocket(listener); err != nil {
			cancel(err)
		}
	})
	defer stopAccept()
	if _, err := fmt.Fprintf(announcement, "%s%d\n", AnnouncementPrefix, listener.Addr().(*net.TCPAddr).Port); err != nil {
		return fmt.Errorf("announcing agent listener: %w", err)
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		return transportError(err)
	}
	defer func() { result = errors.Join(result, closeSocket(conn)) }()
	if err := listener.Close(); err != nil {
		return transportError(err)
	}
	stopConn := interruptOnCancel(ctx, conn)
	defer func() { result = errors.Join(result, stopConn()) }()
	if err := conn.SetDeadline(time.Now().Add(HandshakeTimeout)); err != nil {
		return transportError(err)
	}
	if err := WriteFrame(conn, []byte(brokerHello)); err != nil {
		return err
	}
	p, err := ReadFrame(conn)
	if err != nil {
		return err
	}
	// A competing guest-loopback connection can fail this VM, never grant authority.
	if string(p) != brokerApplied {
		return errors.New("agent broker did not acknowledge application")
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return transportError(err)
	}
	socket.SetUnlinkOnClose(false)
	defer func() { result = errors.Join(result, closeSocket(socket)) }()
	owned, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("checking owned agent socket: %w", err)
	}
	defer func() {
		current, err := os.Lstat(path)
		// Old cleanup must never unlink a replacement socket.
		if err == nil && os.SameFile(owned, current) {
			result = errors.Join(result, os.Remove(path))
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}()
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("protecting agent socket: %w", err)
	}
	if err := WriteFrame(conn, []byte(brokerReady)); err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return transportError(err)
	}
	err = serveClients(ctx, socket, conn)
	if errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func serveClients(parent context.Context, listener *net.UnixListener, broker net.Conn) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	stop := context.AfterFunc(ctx, func() {
		if err := errors.Join(closeSocket(listener), closeSocket(broker)); err != nil {
			cancel(err)
		}
	})
	defer stop()
	var pending atomic.Bool
	responses := make(chan []byte, 1)
	received := make(chan struct{})
	go func() {
		defer close(received)
		for {
			p, err := readConnFrame(ctx, broker)
			if err != nil {
				cancel(err)
				return
			}
			// Defend request/response correlation against unsolicited or late frames.
			if !pending.CompareAndSwap(true, false) {
				cancel(errors.New("unsolicited agent reply"))
				return
			}
			select {
			case responses <- p:
			case <-ctx.Done():
				return
			}
		}
	}()
	var clients sync.WaitGroup
	defer func() { cancel(closeSocket(broker)); clients.Wait(); <-received }()
	slots := make(chan struct{}, MaxClients)
	serial := make(chan struct{}, 1)
	for {
		client, err := listener.AcceptUnix()
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				return transportError(cause)
			}
			return transportError(err)
		}
		// Refuse excess clients before allocating a frame or spawning a goroutine.
		select {
		case slots <- struct{}{}:
		default:
			if err := closeSocket(client); err != nil {
				return err
			}
			continue
		}
		clients.Add(1)
		go func() {
			defer clients.Done()
			defer func() { <-slots }()
			defer func() {
				if err := closeSocket(client); err != nil {
					cancel(err)
				}
			}()
			stop := context.AfterFunc(ctx, func() {
				if err := closeSocket(client); err != nil {
					cancel(err)
				}
			})
			defer stop()
			for {
				if err := client.SetDeadline(time.Now().Add(ExchangeTimeout)); err != nil {
					return
				}
				p, err := ReadFrame(client)
				if err != nil {
					return
				}
				if !ValidRequest(p) {
					if WriteFrame(client, []byte{5}) != nil {
						return
					}
					continue
				}
				request, stopRequest := context.WithTimeout(ctx, ExchangeTimeout)
				select {
				case serial <- struct{}{}:
				case <-request.Done():
					stopRequest()
					return
				}
				response, err := exchange(request, broker, p, responses, &pending)
				if err != nil {
					cancel(err)
				}
				<-serial
				stopRequest()
				// Never replay a sign whose response was lost or whose broker failed.
				if err != nil || ctx.Err() != nil {
					return
				}
				if WriteFrame(client, response) != nil {
					return
				}
			}
		}()
	}
}

func exchange(ctx context.Context, broker net.Conn, p []byte, responses <-chan []byte, pending *atomic.Bool) ([]byte, error) {
	deadline, _ := ctx.Deadline()
	if err := broker.SetWriteDeadline(deadline); err != nil {
		return nil, transportError(err)
	}
	pending.Store(true)
	if err := WriteFrame(broker, p); err != nil {
		return nil, err
	}
	select {
	case response := <-responses:
		if !validResponse(p, response) {
			return nil, errors.New("invalid agent response")
		}
		return response, transportError(ctx.Err())
	case <-ctx.Done():
		return nil, transportError(ctx.Err())
	}
}

// EOF, cancellation and owner cleanup can all close the same socket. A repeated
// close is already-complete cleanup, not a new transport failure.
func closeSocket(c io.Closer) error {
	err := c.Close()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return transportError(err)
}
