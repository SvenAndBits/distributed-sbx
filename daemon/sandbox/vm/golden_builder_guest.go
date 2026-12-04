//go:build sandboxvm

package vm

import (
	"context"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

type sdkGoldenGuest struct{ sb *microsandbox.Sandbox }

func (g sdkGoldenGuest) Prepare(ctx context.Context, cfg *sandbox.Config) error {
	if _, err := managedReadiness(ctx, g.sb, true); err != nil {
		return err
	}
	return refreshGuestTools(ctx, g.sb, cfg, nil)
}

func (g sdkGoldenGuest) Run(ctx context.Context, command string, args []string, env map[string]string, root bool) (goldenOutput, error) {
	opts := []microsandbox.ExecOption{microsandbox.WithExecEnv(env)}
	if root {
		opts = append(opts, microsandbox.WithExecUser("0"))
	}
	out, err := g.sb.Exec(ctx, command, args, opts...)
	if err != nil {
		return goldenOutput{}, fmt.Errorf("execute golden guest command: %w", err)
	}
	return goldenOutput{code: out.ExitCode(), stdout: out.Stdout(), stderr: out.Stderr()}, nil
}
