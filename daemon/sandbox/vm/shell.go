//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"path"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// Shell runs one shell script inside a topic's running VM. It is the exec
// primitive the node's guest-side work that is neither a terminal nor a file
// reaches for — today the terminal's shell resolution and the stats reading —
// and it implements guestshell.Shell. RunAsRoot is the same exec as the
// guest's root, which the stats reading needs and nothing else does.
//
// The script runs as the image's own user, in the guest's own login
// environment, the way every other exec here does: the runtime's filesystem API
// is the guest's root-owned init, but an exec is whoever the image declares.
type Shell struct {
	sb *microsandbox.Sandbox
}

// NewShell is the shell over one running sandbox.
func NewShell(sb *microsandbox.Sandbox) *Shell { return &Shell{sb: sb} }

// Home is the guest user's home directory, asked of the guest.
//
// Asked with no environment of the caller's: this is `$HOME` as the guest's own
// login environment has it, which is where preparation resolved `~/` when it
// cloned. A topic that declares HOME in
// its `env.vars` moves the environment its terminals run with and does not move
// this.
//
// Uncached, like the rest of this type: one Shell is made per request and the
// caller keeps the answer for as long as it needs it. Files caches its own because it is long-lived
// and answers file requests for as long as the topic runs, which this is not.
func (s *Shell) Home(ctx context.Context) (string, error) {
	return guestPath(ctx, s.sb, "~/")
}

// Run executes script in the guest and answers with what it printed on each
// stream and the status it exited with.
//
// cwd is an absolute guest directory. Absolute rather than rooted here on the
// caller's behalf, because rooting it would be a second guest exec per request
// to ask where the home is: the caller has that answer from Home and keeps it,
// so the exec below is the only one a request costs.
//
// env is added to the guest's login environment rather than replacing it, so
// the image's own PATH survives.
//
// The error is the exec failing to run. A script that ran and exited non-zero
// is not one: its status and its stderr are the caller's to read.
func (s *Shell) Run(
	ctx context.Context, script, cwd string, env map[string]string,
) (string, string, int, error) {
	return s.run(ctx, script, cwd, env)
}

// RunAsRoot is Run as the guest's root rather than the image's user, for a
// read the image's user is not allowed to make — the listening sockets of
// processes it does not own.
func (s *Shell) RunAsRoot(
	ctx context.Context, script, cwd string, env map[string]string,
) (string, string, int, error) {
	return s.run(ctx, script, cwd, env, microsandbox.WithExecUser("0"))
}

func (s *Shell) run(
	ctx context.Context, script, cwd string, env map[string]string, extra ...microsandbox.ExecOption,
) (string, string, int, error) {
	if cwd == "" || !path.IsAbs(cwd) {
		return "", "", 0, fmt.Errorf("a guest shell needs an absolute working directory, not %q", cwd)
	}
	opts := append([]microsandbox.ExecOption{microsandbox.WithExecCwd(cwd)}, extra...)
	var err error
	env, err = guestExecEnv(ctx, s.sb, env)
	if err != nil {
		return "", "", 0, err
	}
	if len(env) > 0 {
		opts = append(opts, microsandbox.WithExecEnv(env))
	}

	out, err := s.sb.Shell(ctx, script, opts...)
	if err != nil {
		return "", "", 0, fmt.Errorf("running a shell in the guest: %w", err)
	}

	return out.Stdout(), out.Stderr(), out.ExitCode(), nil
}
