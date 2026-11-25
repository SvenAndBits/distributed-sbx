package stats

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Exercise exit classification with real processes, not a replacement lsof.
// The macOS listener tests separately exercise the actual inventory command.
func TestLsofExecution(t *testing.T) {
	for _, test := range []struct {
		name, script, output string
		failed               bool
		status               int
	}{
		{name: "success", script: "printf 'p123\\nn/\\n'", output: "p123\nn/\n"},
		{name: "no matches", script: "exit 1"},
		{name: "partial matches", script: "printf 'p123\\nn/\\n'; exit 1", output: "p123\nn/\n"},
		{name: "diagnosed failure", script: "echo 'query failed' >&2; exit 1", failed: true, status: 1},
		{name: "unexpected status", script: "exit 2", failed: true, status: 2},
		{name: "failed partial output", script: "printf 'p123\\nn/\\n'; exit 2", failed: true, status: 2},
		{name: "signal", script: "kill -TERM $$", failed: true, status: -1},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, err := lsofOutput(t.Context(), exec.CommandContext(t.Context(), "bash", "-c", test.script))
			if test.failed {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != test.status {
					t.Fatalf("query error = %v, want exit status %d", err, test.status)
				}
				if out != nil {
					t.Fatalf("failed query returned inventory %q", out)
				}
				return
			}
			if err != nil || string(out) != test.output {
				t.Fatalf("query = %q, %v; want %q", out, err, test.output)
			}
		})
	}
	t.Run("cannot start", func(t *testing.T) {
		_, err := lsofOutput(t.Context(), exec.CommandContext(t.Context(), filepath.Join(t.TempDir(), "absent")))
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing command: %v", err)
		}
	})
	t.Run("cancel running query", func(t *testing.T) {
		ready, report := testPipe(t)
		block, hold := testPipe(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// The shell reports readiness then blocks on an open pipe. Cancellation
		// happens only after it has started; no timing guess or busy loop is needed.
		cmd := exec.CommandContext(ctx, "bash", "-c", "printf 'ready\\n' >&3; read -r <&4")
		cmd.ExtraFiles = []*os.File{report, block}
		done := make(chan error, 1)
		go func() {
			_, err := lsofOutput(ctx, cmd)
			done <- err
		}()
		started := make(chan error, 1)
		go func() {
			line, err := bufio.NewReader(ready).ReadString('\n')
			if err == nil && line != "ready\n" {
				err = errors.New("query returned an unexpected readiness line: " + line)
			}
			started <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("query exited before readiness: %v", err)
		case err := <-started:
			if err != nil {
				// Release the blocked shell before reporting a readiness failure.
				cancel()
				_ = hold.Close()
				if queryErr := <-done; !errors.Is(queryErr, context.Canceled) {
					t.Errorf("canceled query after readiness failure: %v", queryErr)
				}
				t.Fatal(err)
			}
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled query: %v", err)
		}
		if cmd.ProcessState == nil || cmd.ProcessState.Success() {
			t.Fatalf("query was not started and reaped after cancellation: %v", cmd.ProcessState)
		}
	})
}

func testPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	return r, w
}
