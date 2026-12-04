package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The resolution script a guest runs is POSIX and behaves the same under the
// two shells an image's /bin/sh is likely to be: a name is looked up on the
// PATH, a custom path is checked as an executable file, entries are tried in
// the list's order, and nothing found is a non-zero exit with a reason.
func TestTheResolutionScriptFindsTheFirstListedShell(t *testing.T) {
	t.Parallel()
	for _, shell := range []string{"sh", "bash"} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Fatalf("this test runs the script under a real %s, and there is none on PATH", shell)
		}
	}

	bin := t.TempDir()
	for _, name := range []string{"bashful", "zshell"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	custom := filepath.Join(bin, "mine")
	if err := os.WriteFile(custom, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	notExecutable := filepath.Join(bin, "plain")
	if err := os.WriteFile(notExecutable, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, shell string, candidates []protocol.ShellCommand) (string, string, int) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), shell, "-c", ResolveShellScript(candidates))
		cmd.Env = []string{"PATH=" + bin}
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("run the script under %s: %v", shell, err)
		}
		return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
	}

	for _, shell := range []string{"sh", "bash"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			// fish is absent, the not-executable custom path is passed over,
			// and bash is the first that resolves: index 2, on the PATH.
			// The names are ones no machine has, so what the script finds is
			// the fake PATH's and not the host's, whatever its profile adds.
			list := []protocol.ShellCommand{
				{Executable: "fishless"}, {Executable: notExecutable}, {Executable: "bashful"}, {Executable: "zshell"},
			}
			out, _, status := run(t, shell, list)
			if status != 0 || strings.TrimSpace(out) != "2 "+filepath.Join(bin, "bashful") {
				t.Fatalf("resolved %q with status %d, want index 2 and the PATH's bashful", out, status)
			}

			// A custom path with a quote in it survives the quoting.
			quoted := filepath.Join(t.TempDir(), "it's mine")
			if err := os.WriteFile(quoted, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			out, _, status = run(t, shell, []protocol.ShellCommand{{Executable: quoted}, {Executable: "bashful"}})
			if status != 0 || strings.TrimSpace(out) != "0 "+quoted {
				t.Fatalf("resolved %q with status %d, want the quoted custom path", out, status)
			}

			out, stderr, status := run(t, shell, []protocol.ShellCommand{{Executable: "fishless"}, {Executable: "nushellish"}})
			if status == 0 || out != "" || !strings.Contains(stderr, "none of the configured shells") {
				t.Fatalf("nothing resolvable: out %q, stderr %q, status %d", out, stderr, status)
			}
		})
	}
}
