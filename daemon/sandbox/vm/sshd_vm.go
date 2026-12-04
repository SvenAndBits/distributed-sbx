//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// EnsureGuestSSHD makes sure the node-managed sshd runs in the topic's guest,
// authorises authorizedKey (one public key line; empty means "authorise nothing
// new"), and reports the login user and host keys. Idempotent; safe to call on
// every connect. env is the launch environment the node hands a terminal's
// guest wrapper; it is completed here the way a terminal's guest exec is (the
// image's environment, the locale, the managed SSH and CA variables) and
// rewritten to the guest disk on every call (IDL 0109). startDir is the
// terminal's working directory, relative to the login user's home or absolute.
// A topic whose image has no sshd answers ErrGuestSSHDMissing.
func (m *Manager) EnsureGuestSSHD(ctx context.Context, topic string, generation uint64, authorizedKey string, env map[string]string, startDir string) (GuestSSHD, error) {
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return GuestSSHD{}, err
	}
	defer release()
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return GuestSSHD{}, err
	}
	name, err := SandboxName(topic, generation)
	if err != nil {
		return GuestSSHD{}, err
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if err != nil {
		return GuestSSHD{}, fmt.Errorf("read sandbox environment for the SSH session: %w", err)
	}
	env, err = guestSSHDLaunchEnv(handle.ConfigJSON(), env)
	if err != nil {
		return GuestSSHD{}, err
	}
	env, err = guestExecEnv(ctx, sb, env)
	if err != nil {
		return GuestSSHD{}, err
	}
	user, err := resolveSSHUser(ctx, sb)
	if err != nil {
		return GuestSSHD{}, err
	}
	// A terminal's relative directory is rooted in the guest home (startGuest).
	if startDir != "" && !path.IsAbs(startDir) {
		startDir = path.Join(user.Home, startDir)
	}
	scriptEnv, session, err := guestSSHDScriptEnv(GuestSSHDDir, GuestSSHDRuntimeDir, user.Name, GuestSSHDPort, authorizedKey, env, startDir)
	if err != nil {
		return GuestSSHD{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, guestSSHDEnsureBudget)
	defer cancel()
	ensure, err := sb.ExecStream(ctx, "/bin/sh", []string{"-c", guestSSHDEnsureScript},
		microsandbox.WithExecUser("0"), microsandbox.WithExecEnv(scriptEnv),
		microsandbox.WithExecStdinPipe(), microsandbox.WithExecTimeout(guestSSHDEnsureBudget))
	if err != nil {
		return GuestSSHD{}, fmt.Errorf("start guest sshd: %w", err)
	}
	defer func() { _ = ensure.Close() }()
	sink := ensure.TakeStdin()
	// The ensure script reads session.env from standard input; without it the
	// session would start without its environment.
	if sink == nil {
		return GuestSSHD{}, errors.New("start guest sshd: the guest exec did not expose stdin")
	}
	// The SDK base64-frames individual writes; keep individual frames small.
	const chunkSize = 32 << 10
	var sendErr error
	for chunk := range slices.Chunk([]byte(session), chunkSize) {
		if _, sendErr = sink.WriteCtx(ctx, chunk); sendErr != nil {
			break
		}
	}
	sendErr = errors.Join(sendErr, sink.Close())
	out, err := ensure.Collect(ctx)
	if err != nil {
		return GuestSSHD{}, fmt.Errorf("start guest sshd: %w", errors.Join(err, sendErr))
	}
	// A script that stopped before reading its input, such as on an image
	// without sshd, reports its own status; an incomplete session.env fails
	// the script's size check.
	return guestSSHDResult(user.Name, out.Stdout(), out.Stderr(), out.ExitCode())
}

// guestSSHDEnsureBudget bounds one ensure: key generation, the configuration
// check and sshd's start, which the script itself waits up to 10 seconds for.
const guestSSHDEnsureBudget = 30 * time.Second
