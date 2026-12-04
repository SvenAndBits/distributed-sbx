//go:build linux || darwin

package fleetagent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
)

// Open is called independently for every accepted client. Close must cancel
// pending hub approval on that client's socket, even on transport failure.
type Session interface {
	Handle(context.Context, []byte) ([]byte, error)
	Close(context.Context) error
}
type Open func(context.Context, string) (Session, error)

type Listener struct {
	socket    *net.UnixListener
	cancel    context.CancelFunc
	done      chan struct{}
	err       error
	path      string
	owned     os.FileInfo
	unlink    sync.Once
	unlinkErr error
}

func ProtectDirectory(directory string) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return transportError(err)
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return transportError(err)
	}
	// Disk integrity: do not follow a symlink or adopt another UID's directory.
	if !info.IsDir() || info.Mode().Perm() != 0o700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("fleet directory must be owned by effective user with mode 0700")
	}
	return nil
}

func Listen(parent context.Context, path, machine string, open Open, report func(error)) (*Listener, error) {
	// Caller contract: client failures must remain observable without logging packets.
	if open == nil || report == nil {
		return nil, errors.New("fleet listener requires open and failure callbacks")
	}
	if err := ProtectDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	// Disk integrity: never unlink an existing listener or arbitrary file.
	if _, err := os.Lstat(path); err == nil {
		return nil, errors.New("fleet agent path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, transportError(err)
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
	if err != nil {
		return nil, transportError(err)
	}
	socket.SetUnlinkOnClose(false)
	owned, err := os.Lstat(path)
	if err != nil {
		return nil, errors.Join(err, socket.Close())
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(err, socket.Close(), removeOwnedSocket(path, owned))
	}
	ctx, cancel := context.WithCancel(parent)
	l := &Listener{socket: socket, cancel: cancel, done: make(chan struct{}), path: path, owned: owned}
	go func() { defer close(l.done); l.err = serve(ctx, socket, machine, open, report) }()
	return l, nil
}

func (l *Listener) Close() error {
	l.cancel()
	err := closeConn(l.socket)
	<-l.done
	l.unlink.Do(func() { l.unlinkErr = removeOwnedSocket(l.path, l.owned) })
	return errors.Join(err, l.err, l.unlinkErr)
}

func removeOwnedSocket(path string, owned os.FileInfo) error {
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return transportError(err)
	}
	// Disk integrity: late cleanup must not unlink another writer's replacement.
	if !os.SameFile(owned, current) {
		return nil
	}
	return transportError(os.Remove(path))
}

func serve(ctx context.Context, listener *net.UnixListener, machine string, open Open, report func(error)) (result error) {
	stop := closeOnCancel(ctx, listener)
	defer func() { result = errors.Join(result, stop()) }()
	var clients sync.WaitGroup
	defer clients.Wait()
	slots := make(chan struct{}, MaxClients)
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return transportError(err)
		}
		// Caller resource bound: refuse excess clients before allocating a frame.
		select {
		case slots <- struct{}{}:
		default:
			if err := conn.Close(); err != nil {
				return transportError(err)
			}
			continue
		}
		clients.Add(1)
		go func() {
			defer clients.Done()
			defer func() { <-slots }()
			if err := ServeClient(ctx, conn, machine, open); err != nil {
				report(err)
			}
		}()
	}
}

// ServeClient is also used by the guest broker's independently muxed streams.
func ServeClient(parent context.Context, conn net.Conn, machine string, open Open) (result error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer func() { result = errors.Join(result, closeConn(conn)) }()
	stop := closeOnCancel(ctx, conn)
	defer func() { result = errors.Join(result, stop()) }()
	opening, stopOpen := context.WithTimeout(ctx, MetadataTimeout)
	client, err := open(opening, machine)
	stopOpen()
	if err != nil {
		// Owner shutdown cancels metadata acquisition before this client can sign.
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	defer func() {
		closing, stopClose := context.WithTimeout(context.WithoutCancel(ctx), MetadataTimeout)
		defer stopClose()
		result = errors.Join(result, client.Close(closing))
	}()
	requests := make(chan []byte, 1)
	readDone := make(chan struct{})
	var readErr error
	go func() {
		defer close(readDone)
		defer cancel() // EOF cancels an approval immediately, without waiting for its deadline.
		for {
			if err := conn.SetReadDeadline(time.Time{}); err != nil {
				readErr = err
				return
			}
			var first [1]byte
			if _, err := io.ReadFull(conn, first[:]); err != nil {
				readErr = err
				return
			}
			if err := conn.SetReadDeadline(time.Now().Add(FrameTimeout)); err != nil {
				readErr = err
				return
			}
			payload, err := sshagent.ReadFrame(io.MultiReader(bytes.NewReader(first[:]), conn))
			if err != nil {
				readErr = err
				return
			}
			// Caller resource bound: ordinary OpenSSH sends one request at a time.
			select {
			case requests <- payload:
			case <-ctx.Done():
				return
			default:
				readErr = errors.New("fleet agent request pipeline exceeds bounds")
				return
			}
		}
	}()
	defer func() {
		cancel()
		result = errors.Join(result, closeConn(conn))
		<-readDone
		if readErr != nil && !errors.Is(readErr, io.EOF) && !clientDisconnected(readErr) {
			result = errors.Join(result, readErr)
		}
	}()
	for {
		var payload []byte
		select {
		case payload = <-requests:
		case <-ctx.Done():
			return nil
		}
		response, err := client.Handle(ctx, payload)
		if err != nil {
			// Agent operations use standard failure replies. Signing diagnostics
			// remain in hubd; authentication payloads must never enter node logs.
			response = []byte{5}
		}
		if ctx.Err() != nil {
			return nil
		} // Peer EOF or owner retirement cancels the approval, never replays its reply.
		if err := conn.SetWriteDeadline(time.Now().Add(FrameTimeout)); err != nil {
			if clientDisconnected(err) {
				return nil
			}
			return transportError(err)
		}
		if err := sshagent.WriteFrame(conn, response); err != nil {
			// A disconnected client can lose an issued signature. That attempt
			// ends without replay; deferred Close still reports hub cleanup errors.
			if clientDisconnected(err) {
				return nil
			}
			return transportError(err)
		}
	}
}

func clientDisconnected(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

func closeConn(c io.Closer) error {
	err := c.Close()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return transportError(err)
}

// Join the cancellation callback before returning so cleanup retains its error
// and no late callback can close a replacement connection after owner release.
func closeOnCancel(ctx context.Context, c io.Closer) func() error {
	done := make(chan struct{})
	var err error
	stop := context.AfterFunc(ctx, func() { err = closeConn(c); close(done) })
	return func() error {
		if !stop() {
			<-done
		}
		return err
	}
}
