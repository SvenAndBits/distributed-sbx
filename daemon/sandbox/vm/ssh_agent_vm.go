//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	sshAgentBinary          = LayerSSHAgent
	sshAgentExitTimeout     = 2 * time.Second
	sshAgentDiagnosticLimit = 4096
)

type sshAgentExec interface {
	Recv(context.Context) (*microsandbox.ExecEvent, error)
	Signal(context.Context, int) error
	Kill(context.Context) error
	Close() error
}

type sshAgentBridge struct {
	lease        *guestRelay
	exec         sshAgentExec
	conn         *tcpConn
	exited       chan struct{} // closed only on an actual exit or failed-to-start event
	observerDone chan struct{}
	stopObserver context.CancelFunc
	done         chan struct{}
	end          sync.Once
	closeOnce    sync.Once
	closeErr     error
	exitErr      error  // published by observerDone
	bridgeErr    error  // published by done
	pid          uint32 // published by announcement
	cancel       context.CancelFunc
}

// StartSSHAgent starts only in the currently attached VM, under its lifecycle
// lock. The existing relay lease registers TCP retirement with every manager
// stop/reset/detach path; no arbitrary guest address escapes this adapter.
func (m *Manager) StartSSHAgent(ctx context.Context, topic string, generation uint64, config SSHAgentConfig) (SSHAgentBridge, error) {
	// Defend the caller contract: there is no unacknowledged/unauthorized mode.
	if config.User == "" || config.RuntimeDir == "" || config.Apply == nil || config.Validate == nil || (config.Handle == nil && config.Serve == nil) {
		return nil, errors.New("incomplete SSH agent binding")
	}
	target, ok := m.GuestRelay(topic, generation)
	if !ok {
		return nil, errors.New("SSH agent VM is not attached")
	}
	lease := target.(*guestRelay)
	release, err := m.locks.acquire(ctx, lease.identity)
	if err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	defer release()
	if err := lease.sshConfirm(ctx); err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	vm, err := sdkSandbox(lease.sandbox)
	if err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	binary := config.Binary
	if binary == "" {
		binary = sshAgentBinary
	} // Git's transport uses the installed Git helper.
	prefix := config.Announcement
	if prefix == "" {
		prefix = sshagent.AnnouncementPrefix
	}
	handle, err := vm.ExecStream(ctx, binary, []string{"--runtime-dir", config.RuntimeDir}, microsandbox.WithExecUser(config.User), microsandbox.WithExecTTY(false))
	if err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	life, cancelLife := context.WithCancel(context.WithoutCancel(ctx))
	observation, stopObserver := context.WithCancel(context.WithoutCancel(ctx))
	b := &sshAgentBridge{lease: lease, exec: handle, exited: make(chan struct{}), observerDone: make(chan struct{}), stopObserver: stopObserver, done: make(chan struct{}), cancel: cancelLife}
	announced := make(chan string, 1)
	go b.observe(observation, announced)
	fail := func(err error) (SSHAgentBridge, error) { return nil, errors.Join(err, b.closeContext(ctx)) }
	startup, cancel := context.WithTimeout(ctx, sshagent.HandshakeTimeout)
	defer cancel()
	var address string
	select {
	case text := <-announced:
		port, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(text, prefix), "\n"), 10, 16)
		if err != nil || port == 0 || !strings.HasPrefix(text, prefix) {
			return fail(errors.New("invalid SSH agent announcement"))
		}
		address = net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10))
	case <-b.observerDone:
		return fail(errors.Join(errors.New("SSH agent exited before announcement"), b.exitErr))
	case <-startup.Done():
		return fail(startup.Err())
	}
	conn, err := dialGuestTCP(startup, lease.sandbox, address)
	if err != nil {
		return fail(err)
	}
	b.conn = conn
	lease.mu.Lock()
	conn.onClose = func() { lease.mu.Lock(); delete(lease.connections, conn); lease.mu.Unlock() }
	lease.connections[conn] = struct{}{}
	lease.mu.Unlock()
	if err := lease.sshConfirm(startup); err != nil {
		return fail(err)
	}
	if config.Connect != nil {
		if err := config.Apply(startup, strings.TrimSpace(lease.bootID)); err != nil {
			return fail(err)
		}
		if err := config.Connect(startup, conn); err != nil {
			return fail(err)
		}
	} else {
		if err := sshagent.ConnectBroker(startup, conn, func(ctx context.Context) error { return config.Apply(ctx, strings.TrimSpace(lease.bootID)) }); err != nil {
			return fail(err)
		}
	}
	go func() {
		select {
		case <-lease.done:
		case <-b.observerDone:
		case <-b.done:
		}
		b.finish(net.ErrClosed)
		// Close serializes cleanup and retains the exec until its terminal event.
		if err := b.closeContext(life); err != nil {
			b.reportCleanup(err)
		}
	}()
	go func() {
		if config.Serve != nil {
			b.finish(config.Serve(life, conn))
			return
		}
		err := sshagent.ServeBroker(life, conn, func(ctx context.Context) error {
			release, err := m.locks.acquire(ctx, lease.identity)
			if err != nil {
				return err
			}
			defer release()
			if err := lease.sshConfirm(ctx); err != nil {
				return err
			}
			return config.Validate(ctx)
		}, config.Handle)
		b.finish(err)
	}()
	return b, nil
}

func (g *guestRelay) sshConfirm(ctx context.Context) error {
	select {
	case <-g.done:
		return net.ErrClosed
	default:
	}
	g.manager.mu.Lock()
	current := g.manager.attached[g.identity]
	g.manager.mu.Unlock()
	// Defend same-generation replacement, including name-resolving SDK calls.
	if current != g.sandbox {
		return errors.New("SSH agent VM handle replaced")
	}
	vm, err := sdkSandbox(g.sandbox)
	if err != nil {
		return err
	}
	boot, err := vm.FS().ReadString(ctx, "/proc/sys/kernel/random/boot_id")
	if err != nil {
		return fmt.Errorf("SSH agent boot identity: %w", err)
	}
	if strings.TrimSpace(boot) == "" || (g.bootID != "" && boot != g.bootID) {
		return errors.New("SSH agent guest boot changed")
	}
	g.bootID = boot
	return nil
}

func (b *sshAgentBridge) observe(ctx context.Context, announced chan<- string) {
	defer close(b.observerDone)
	var startup strings.Builder
	announcedOnce := false
	diagnostics := 0
	for {
		event, err := b.exec.Recv(ctx)
		if err != nil {
			b.exitErr = &RemoteCleanupUnknown{Cause: err}
			return
		}
		switch event.Kind {
		case microsandbox.ExecEventStarted:
			b.pid = event.PID
		case microsandbox.ExecEventStdout:
			// Defend exec capture bounds; stdout has precisely one metadata line.
			if announcedOnce || startup.Len()+len(event.Data) > sshagent.MaxAnnouncement {
				b.exitErr = errors.New("unexpected SSH helper stdout")
				b.finish(b.exitErr)
				continue
			}
			startup.Write(event.Data)
			if strings.Contains(startup.String(), "\n") {
				announcedOnce = true
				announced <- startup.String()
			}
		case microsandbox.ExecEventStderr:
			diagnostics = min(sshAgentDiagnosticLimit+1, diagnostics+len(event.Data))
			if diagnostics > sshAgentDiagnosticLimit {
				b.exitErr = errors.New("SSH helper diagnostic bound exceeded")
				b.finish(b.exitErr)
			}
		case microsandbox.ExecEventExited:
			if event.ExitCode != 0 {
				b.exitErr = errors.Join(b.exitErr, fmt.Errorf("SSH helper exited %d", event.ExitCode))
			}
			close(b.exited)
			return
		case microsandbox.ExecEventFailed:
			b.exitErr = errors.New("SSH helper failed to start")
			close(b.exited)
			return
		case microsandbox.ExecEventDone:
			b.exitErr = &RemoteCleanupUnknown{Cause: errors.New("SSH helper stream ended without exit")}
			return
		default:
			b.exitErr = errors.New("unexpected SSH helper exec event")
			b.finish(b.exitErr)
		}
	}
}

func (b *sshAgentBridge) Done() <-chan struct{} { return b.done }
func (b *sshAgentBridge) Wait() error           { <-b.done; return b.bridgeErr }
func (b *sshAgentBridge) finish(err error)      { b.end.Do(func() { b.bridgeErr = err; close(b.done) }) }

// Close implements SSHAgentBridge's context-free owner cleanup contract.
func (b *sshAgentBridge) Close() error { return b.closeContext(context.Background()) }

func (b *sshAgentBridge) closeContext(parent context.Context) error {
	first := false
	b.closeOnce.Do(func() {
		first = true
		b.finish(nil)
		b.cancel()
		// The bridge's own connection closes in order, so the helper reads the
		// broker's end as an end of stream and exits cleanly; the lease then
		// resets whatever else it holds.
		if b.conn != nil {
			b.closeErr = b.conn.Close()
		}
		b.closeErr = errors.Join(b.closeErr, b.lease.Close())
		wait := func() bool {
			timer := time.NewTimer(sshAgentExitTimeout)
			defer timer.Stop()
			select {
			case <-b.exited:
				return true
			case <-b.observerDone:
				// A transport error ended observation, not necessarily the guest.
				select {
				case <-b.exited:
					return true
				default:
					return false
				}
			case <-timer.C:
				return false
			}
		}
		observed := wait()
		for _, signal := range []int{int(syscall.SIGTERM), int(syscall.SIGKILL)} {
			if observed {
				break
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), sshAgentExitTimeout)
			b.closeErr = errors.Join(b.closeErr, b.exec.Signal(ctx, signal))
			cancel()
			observed = wait()
		}
		if !observed {
			b.closeErr = errors.Join(b.closeErr, &RemoteCleanupUnknown{Cause: errors.New("SSH helper exit unobserved after escalation")})
		}
		// The pinned SDK cancellation path joins its FFI call before Recv returns.
		// Cancel and join our own observer before releasing its local handle. A
		// cancelled observer does not close exited or settle remote cleanup proof.
		b.stopObserver()
		<-b.observerDone
		b.closeErr = errors.Join(b.closeErr, b.exitErr, b.exec.Close())
	})
	if first {
		return b.closeErr
	}
	// The first close released every resource and reported its outcome. A
	// later close repeats only an unconfirmed guest release, which remains
	// true until the VM is replaced; anything else would fail every later
	// Restart, Stop or Delete with an outcome already reported.
	var unknown *RemoteCleanupUnknown
	if errors.As(b.closeErr, &unknown) {
		return unknown
	}
	return nil
}

func (b *sshAgentBridge) reportCleanup(err error) {
	logger := b.lease.manager.log
	// Standalone managers still expose unknown asynchronous cleanup to operators.
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("SSH agent cleanup failed", "identity", b.lease.identity, "error", err)
}
