//go:build sandboxvm

package vm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// Real child tests exercise Failed and Cleanup without substituting testing.T.
// Only the inaccessible VM runtime is fake; logs and process exits are real.
func TestManagedDockerCleanupRetainsFailureLogs(t *testing.T) {
	const modeEnv = "DISTRIBUTED_MANAGED_DOCKER_DIAGNOSTIC_TEST_MODE"
	const rootEnv = "DISTRIBUTED_MANAGED_DOCKER_DIAGNOSTIC_TEST_ROOT"
	const topic = "tpc_diagnostic_cleanup"
	if mode := os.Getenv(modeEnv); mode != "" { // Child-test dispatch, not a runtime prerequisite.
		root := os.Getenv(rootEnv)
		m, runtime := fakeManager(t)
		m.UseLogRoot(root)
		createFake(t, m, topic)
		requireFakeState(t, m, topic, StateRunning)
		runtime.enter = func(call fakeCall) {
			if call.op == "RemoveSandbox" { // Record the removal boundary for the ordering assertion.
				t.Log("owned sandbox removal")
			}
		}
		name, _ := resourceNames(t, topic)
		for _, file := range []string{"runtime.log", "kernel.log", "exec.log"} {
			if err := os.WriteFile(filepath.Join(LogDir(root, name), file), []byte("owned diagnostic evidence\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Registered first so this verifies owns' cleanup after it has run.
		t.Cleanup(func() {
			state, err := m.State(context.Background(), topic, 1)
			if err != nil || state != StateAbsent {
				t.Fatalf("cleanup did not remove the fake VM: state=%s error=%v", state, err)
			}
			if err := os.WriteFile(filepath.Join(root, "cleanup-completed"), []byte("removed\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		owns(t, m, topic)
		if mode == "failure" { // Deliberate child failure tests retention after successful deletion.
			t.Fatal("deliberate managed Docker diagnostic failure")
		}
		return
	}
	for _, mode := range []string{"success", "failure"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestManagedDockerCleanupRetainsFailureLogs$", "-test.v")
			cmd.Env = append(os.Environ(), modeEnv+"="+mode, rootEnv+"="+root)
			output, err := cmd.CombinedOutput()
			if mode == "failure" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(output, []byte("deliberate managed Docker diagnostic failure")) {
					t.Fatalf("child did not report the deliberate failure: %v\n%s", err, output)
				}
			} else if err != nil {
				t.Fatalf("successful child failed: %v\n%s", err, output)
			}
			if content, err := os.ReadFile(filepath.Join(root, "cleanup-completed")); err != nil || string(content) != "removed\n" {
				t.Fatalf("normal cleanup did not complete: %q, %v\n%s", content, err, output)
			}
			name, _ := resourceNames(t, topic)
			logs := LogDir(root, name)
			if mode == "success" {
				if _, err := os.Stat(logs); !os.IsNotExist(err) {
					t.Fatalf("successful child retained logs: %v\n%s", err, output)
				}
				return
			}
			for _, file := range []string{"runtime.log", "kernel.log", "exec.log"} {
				content, err := os.ReadFile(filepath.Join(logs, file))
				if err != nil || string(content) != "owned diagnostic evidence\n" {
					t.Fatalf("failed child lost %s: %q, %v\n%s", file, content, err, output)
				}
			}
			for _, want := range []string{"retained sandbox logs: " + logs, "owned diagnostic evidence", "guest cleanup diagnostics unavailable:"} {
				if !strings.Contains(string(output), want) {
					t.Fatalf("child omitted %q:\n%s", want, output)
				}
			}
			diagnosed := bytes.Index(output, []byte("owned diagnostic evidence"))
			removed := bytes.Index(output, []byte("owned sandbox removal"))
			if diagnosed < 0 || removed <= diagnosed {
				t.Fatalf("failure diagnostics did not precede VM removal:\n%s", output)
			}
		})
	}
}

func TestManagedDockerPhaseKeepsExpiredContext(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("precondition: context must already be expired")
	}
	called := false
	managedDockerPhase(t, ctx, "expired phase", func() {
		called = true
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("phase replaced the expired context: %v", ctx.Err())
		}
	})
	if !called {
		t.Fatal("phase skipped the callback for an expired context")
	}
}

func TestManagedDockerFailureDiagnosticsSyntax(t *testing.T) {
	for _, script := range []string{managedDockerFailureDiagnostics, managedDockerProfileScript} {
		cmd := exec.CommandContext(t.Context(), "bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("guest diagnostic script syntax: %v\n%s", err, output)
		}
	}
}

func TestManagedDockerObserverBootBarrier(t *testing.T) {
	runtime := newFakeRuntime()
	called := false
	observed := managedDockerObservedRuntime{vmRuntime: runtime, created: func(ctx context.Context, sb attachedSandbox) {
		called = true
		if ctx != t.Context() || sb.Name() != "observer-boot" {
			t.Fatal("callback did not receive the boot context and returned handle")
		}
	}}
	if _, err := observed.CreateSandbox(t.Context(), "observer-boot", microsandbox.WithImage(managedImage)); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("SDK boot returned before observer admission")
	}
	called = false
	runtime.fail("CreateSandbox", errors.New("boot failed"))
	if _, err := observed.CreateSandbox(t.Context(), "failed-boot"); err == nil {
		t.Fatal("precondition: SDK boot must fail")
	}
	if called {
		t.Fatal("failed SDK boot admitted an observer")
	}
}

func TestManagedDockerObserverCancellationBeforeTimer(t *testing.T) {
	root := t.TempDir()
	observer := startManagedDockerObserver(t.Context(), root, "cancelled", []time.Duration{time.Hour},
		func(context.Context, io.Writer) error { return errors.New("unexpected observation") })
	if err := observer.stop(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("cancellation admitted a profile: %v, %v", entries, err)
	}
}

// A real child blocks on a pipe after writing evidence. Cancellation must join
// it, leave the partial profile/error on disk, and finish before caller cleanup.
// This exercises observer ownership, not native Docker/VM acceptance.
func TestManagedDockerObserverJoinsActiveProfile(t *testing.T) {
	root := t.TempDir()
	ready := make(chan struct{})
	var process *exec.Cmd
	observer := startManagedDockerObserver(t.Context(), root, "active", []time.Duration{0}, func(ctx context.Context, w io.Writer) (result error) {
		input, release, err := os.Pipe()
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, input.Close(), release.Close()) }()
		process = exec.CommandContext(ctx, "bash", "-c", "printf 'owned pretermination profile\\n'; read -r release")
		process.Stdin = input
		output, err := process.StdoutPipe()
		if err != nil {
			return err
		}
		if err := process.Start(); err != nil {
			return err
		}
		const evidence = "owned pretermination profile\n"
		_, copyErr := io.CopyN(w, output, int64(len(evidence)))
		close(ready) // The real child has written its profile and is blocked on stdin.
		return errors.Join(copyErr, process.Wait(), ctx.Err())
	})
	select {
	case <-ready:
	case err := <-observer.done:
		observer.cancel()
		t.Fatalf("profile ended before its process barrier: %v", err)
	case <-t.Context().Done():
		t.Fatalf("profile child did not reach its output barrier: %v", observer.stop())
	}
	if err := observer.stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted profile did not report cancellation: %v", err)
	}
	if process.ProcessState == nil { // Wait populates ProcessState only after reaping the real child.
		t.Fatal("observer returned without joining its child")
	}
	content, err := os.ReadFile(filepath.Join(root, "docker-startup-active-1.log"))
	if err != nil || !bytes.Contains(content, []byte("owned pretermination profile")) || !bytes.Contains(content, []byte("context canceled")) {
		t.Fatalf("partial profile or cancellation lost: %s, %v", content, err)
	}
}

func TestManagedDockerObserverScheduledProfiles(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	completed := make(chan struct{})
	calls := 0
	observer := startManagedDockerObserver(ctx, root, "scheduled", []time.Duration{0, 0}, func(ctx context.Context, w io.Writer) error {
		cmd := exec.CommandContext(ctx, "bash", "-c", "printf 'scheduled profile\\n'")
		cmd.Stdout = w
		err := cmd.Run()
		calls++
		if calls == 2 { // Both observational timers have fired, with real process completion.
			close(completed)
		}
		return err
	})
	var result error
	select {
	case <-completed:
		result = observer.stop()
	case result = <-observer.done:
		observer.cancel()
	case <-t.Context().Done():
		t.Fatalf("scheduled profiles did not complete: %v", observer.stop())
	}
	if result != nil || calls != 2 {
		t.Fatalf("scheduled profile completion: calls=%d, error=%v", calls, result)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 2 {
		t.Fatalf("scheduled profiles = %v, %v", entries, err)
	}
}
