//go:build sandboxvm

package vm

import (
	"context"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// EnsureGuestSSHD makes sure the node-managed sshd runs in the topic's guest,
// authorises authorizedKey (one public key line; empty means "authorise nothing
// new"), and reports the login user and host keys. Idempotent; safe to call on
// every connect. env and startDir are what a hub terminal of the topic gets;
// they are rewritten to the guest disk on every call (IDL 0109). A topic whose
// image has no sshd answers ErrGuestSSHDMissing.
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
	user, err := resolveSSHUser(ctx, sb)
	if err != nil {
		return GuestSSHD{}, err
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
