//go:build sandboxvm

package vm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	guestFileReleaseTimeout = 5 * time.Second
	guestFileKillTimeout    = 10 * time.Second
)

// PinPath uses the SDK's exec/stdin lifecycle to keep one guest descriptor
// open. The SDK's filesystem API has offset reads but no open-handle API.
// /proc/<pid>/fd/3 reopens that same file even if the original path is replaced.
func (f *Files) PinPath(ctx context.Context, root, p string) (files.PinnedPath, error) {
	at, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return nil, err
	}
	// Match filesystem RPC identity, independently of the image's session user.
	handle, err := f.sb.ExecStream(ctx, "/bin/sh", []string{"-c", `exec 3< "$1" || exit; readlink -n -- /proc/self/fd/3 || exit; printf '\000'; IFS= read -r release`, "media-file", at}, microsandbox.WithExecStdinPipe(), microsandbox.WithExecUser("0"))
	if err != nil {
		return nil, fmt.Errorf("open pinned guest file: %w", err)
	}
	pin := &pinnedGuestPath{handle: handle, stdin: handle.TakeStdin()}
	var output []byte
	for {
		event, err := handle.Recv(ctx)
		if err != nil {
			return nil, fmt.Errorf("receive pinned guest file: %w", errors.Join(err, pin.Close(ctx)))
		}
		switch event.Kind {
		case microsandbox.ExecEventStarted:
			pin.pid = event.PID
		case microsandbox.ExecEventStdout:
			output = append(output, event.Data...)
			if end := bytes.IndexByte(output, 0); end >= 0 {
				pin.resolved = string(output[:end])
				// Caller validation: an opened descriptor must identify an absolute
				// target and a live holder, not command output or a relative alias.
				if pin.pid == 0 || pin.stdin == nil || !strings.HasPrefix(pin.resolved, "/") {
					return nil, errors.Join(fmt.Errorf("guest did not identify its opened file"), pin.Close(ctx))
				}
				return pin, nil
			}
		case microsandbox.ExecEventFailed, microsandbox.ExecEventExited:
			pin.terminal = true
			return nil, errors.Join(fmt.Errorf("guest could not open the media file"), pin.Close(ctx))
		case microsandbox.ExecEventDone:
			return nil, errors.Join(fmt.Errorf("guest did not confirm its opened file"), pin.Close(ctx))
		}
	}
}

type pinnedGuestPath struct {
	handle   *microsandbox.ExecHandle
	stdin    *microsandbox.ExecSink
	pid      uint32
	resolved string
	terminal bool
}

func (p *pinnedGuestPath) ResolvedPath() string   { return p.resolved }
func (p *pinnedGuestPath) DescriptorPath() string { return fmt.Sprintf("/proc/%d/fd/3", p.pid) }
func (p *pinnedGuestPath) Close(ctx context.Context) error {
	var releaseErr error
	// Resource integrity: never call ExecSink.Close here. That SDK method uses
	// context.Background and can block indefinitely. A newline releases read
	// through WriteCtx, which the SDK actually cancels and joins on deadline.
	if !p.terminal && ctx.Err() == nil && p.stdin != nil {
		release, cancel := context.WithTimeout(ctx, guestFileReleaseTimeout)
		_, releaseErr = p.stdin.WriteCtx(release, []byte("\n"))
		if releaseErr == nil {
			_, releaseErr = p.handle.Wait(release)
			p.terminal = releaseErr == nil
		}
		cancel()
	}
	// Resource integrity: failed release, failed wait, cancellation or a missing
	// stdin owner requires termination and a new wait that confirms that exit.
	// This is termination confirmation, not a retry of the graceful operation.
	if !p.terminal {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), guestFileKillTimeout)
		killErr := p.handle.Kill(cleanup)
		_, waitErr := p.handle.Wait(cleanup)
		cancel()
		if waitErr != nil {
			// Keep the SDK's control handle if exit could not be confirmed;
			// releasing it would discard the only remaining process ownership.
			return fmt.Errorf("could not terminate and join guest file holder %d: %w", p.pid, errors.Join(releaseErr, killErr, waitErr))
		}
		p.terminal = true
		releaseErr = errors.Join(releaseErr, killErr)
	}
	// Native msb_exec_close only removes the exec/stdin registry entries. It
	// performs no guest RPC and is safe only after exit has been confirmed.
	if err := errors.Join(releaseErr, p.handle.Close()); err != nil {
		return fmt.Errorf("close pinned guest file: %w", err)
	}
	return nil
}
