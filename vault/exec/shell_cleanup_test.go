//go:build unix

package vaultexec

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"testing"
)

func TestStartShellJoinsAfterAssertionFailure(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"starting", "running"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestStartShellAssertionFailureProcess$")
			cmd.Env = append(os.Environ(), "VAULT_SHELL_CLEANUP_FAILURE="+mode)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("assertion subprocess must fail: err=%v output=%s", err, output)
			}
			if !bytes.Contains(output, []byte("intentional assertion failure")) || !bytes.Contains(output, []byte("shell cleanup joined and released files")) {
				t.Fatalf("assertion subprocess did not complete cleanup checks: %s", output)
			}
			if bytes.Contains(output, []byte("DATA RACE")) {
				t.Fatalf("assertion cleanup raced: %s", output)
			}
		})
	}
}

// Run a genuine fatal assertion separately so the parent can require its failure
// while still checking cleanup after testing has unwound the failing subtest.
func TestStartShellAssertionFailureProcess(t *testing.T) {
	mode := os.Getenv("VAULT_SHELL_CLEANUP_FAILURE")
	if mode == "" {
		return
	}
	if mode != "starting" && mode != "running" {
		t.Fatalf("unknown cleanup failure mode %q", mode)
	}
	requested := make(chan struct{})
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if mode == "starting" {
			close(requested)
			<-r.Context().Done()
			return
		}
		writeProfiles(t, w, approvedProfile())
	})
	var shell runningShell
	var path, endpoint string
	t.Run("fails-with-owned-invocation", func(t *testing.T) {
		// Both the shell and its descendant hold the inherited descriptors until
		// process-group cancellation; readiness comes from the descendant itself.
		script := `exec 3<&0; bash -c 'printf "%s\n" "$GOOGLE_APPLICATION_CREDENTIALS"; read -r value' <&3 & wait`
		shell = startShell(t, t.Context(), client, script, "", nil)
		if mode == "starting" {
			<-requested
		} else {
			path = shellLine(t, shell)
			endpoint = readADC(t, path).TokenURL
		}
		t.Fatal("intentional assertion failure")
	})
	select {
	case <-shell.done:
	default:
		t.Fatal("cleanup returned before joining Run")
	}
	if _, err := shell.input.WriteString("after cleanup\n"); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("cleanup did not close input: %v", err)
	}
	if mode == "running" {
		if shell.result.err != nil {
			t.Fatalf("running child cleanup failed: %v", shell.result.err)
		}
		assertCleaned(t, path, endpoint)
	} else if shell.result.err == nil {
		t.Fatal("starting invocation did not observe cancellation")
	}
	if _, err := fmt.Fprintln(os.Stdout, "shell cleanup joined and released files"); err != nil {
		t.Fatal(err)
	}
}
