package node_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// shellsOf is a shell list with one program the test chose, first and on, as
// the custom entry, and sh last — the shape a test that wants a particular
// terminal program asks for.
func shellsOf(executable string, args ...string) protocol.ShellList {
	list := protocol.ShellList{Entries: []protocol.ShellEntry{
		{Kind: protocol.ShellCustom, Enabled: true, Paths: []string{executable}, Args: args},
	}}
	for _, entry := range protocol.DefaultShellList().Entries {
		if entry.Kind != protocol.ShellCustom {
			entry.Enabled = entry.Kind == protocol.ShellSh
			list.Entries = append(list.Entries, entry)
		}
	}
	return list
}

// hostShell stands in for a guest's shell by running the script on this
// machine's /bin/sh: a real POSIX shell over a real PATH, which is what the
// resolution script is written for.
type hostShell struct{}

func (hostShell) Run(ctx context.Context, script, cwd string, env map[string]string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Dir = cwd
	cmd.Env = os.Environ()
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), 0, err
}

// answeringShell is a guest that answers the resolution script with a fixed
// line and keeps the script it was asked to run, so a test can prove the
// guest's answer, not the host's PATH, is what a sandboxed terminal runs.
type answeringShell struct {
	answer string
	script string
}

func (a *answeringShell) Run(_ context.Context, script, _ string, _ map[string]string) (string, string, int, error) {
	a.script = script
	return a.answer + "\n", "", 0, nil
}
