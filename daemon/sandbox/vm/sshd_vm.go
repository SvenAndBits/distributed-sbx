//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"path"

	"github.com/SvenAndBits/distributed-sbx/protocol"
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
	scriptEnv, err := guestSSHDScriptEnv(GuestSSHDDir, GuestSSHDRuntimeDir, user.Name, GuestSSHDPort, authorizedKey, env, startDir)
	if err != nil {
		return GuestSSHD{}, err
	}
	out, err := sb.Shell(ctx, guestSSHDEnsureScript, microsandbox.WithExecUser("0"), microsandbox.WithExecEnv(scriptEnv))
	if err != nil {
		return GuestSSHD{}, fmt.Errorf("start guest sshd: %w", err)
	}
	return guestSSHDResult(user.Name, out.Stdout(), out.Stderr(), out.ExitCode())
}
