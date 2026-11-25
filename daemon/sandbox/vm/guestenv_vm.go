//go:build sandboxvm

package vm

import (
	"context"
	"fmt"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// guestExecEnv adds runtime-owned facts at execution, including after a node
// reconnect. A project declaration cannot tell whether a boot installed a CA:
// clone credentials, OAuth grants and setup tokens can enable interception too.
func guestExecEnv(ctx context.Context, sb *microsandbox.Sandbox, env map[string]string) (map[string]string, error) {
	env, err := guestSSHEnv(ctx, sb, env)
	if err != nil {
		return nil, err
	}
	exists, err := sb.FS().Exists(ctx, GuestInterceptionCA)
	if err != nil {
		return nil, fmt.Errorf("inspect guest interception CA: %w", err)
	}
	// Defend guest processes from a path to an anchor this boot did not install.
	delete(env, CAGuestEnvVar)
	if exists {
		env[CAGuestEnvVar] = GuestInterceptionCA
	}
	return env, nil
}
