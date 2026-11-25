package pty

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestIdentityRejectsReusedPIDBeforeSignal(t *testing.T) {
	const fixtureBudget = 5 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), fixtureBudget)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", `printf 'ready\n'; while IFS= read -r line; do printf '%s\n' "$line"; done`)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	reader := bufio.NewReader(stdout)
	// The shell's marker proves exec and argument initialization completed before capture.
	if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("identity fixture not ready: %q %v", line, err)
	}
	identity := readProcessState(cmd.Process.Pid)
	if identity.Err != nil || identity.Birth == "" || identity.PGID <= 0 {
		t.Fatalf("incomplete live identity: %+v", identity)
	}
	old := identity
	old.Birth += "-previous-lifetime"
	if err := signalIdentity(Proc{PID: cmd.Process.Pid, Identity: old}, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(stdin, "still-running"); err != nil {
		t.Fatal(err)
	}
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "still-running" {
		t.Fatalf("unrelated lifetime received signal: %q %v", line, err)
	}
	// Survivor confirmation must not blame a new occupant of a captured PID.
	if left := alive([]Proc{{PID: cmd.Process.Pid, Identity: old}}); len(left) != 0 {
		t.Fatalf("reused PID reported as survivor: %+v", left)
	}
}

func TestIdentitySignalsOnlyTheCapturedLifetime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", `printf 'ready\n'; while IFS= read -r line; do printf '%s\n' "$line"; done`)
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	// Start reports exec, not completion of Bash startup. A real output
	// gate makes a running shell a precondition rather than a timing guess.
	reader := bufio.NewReader(stdout)
	if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("Bash did not become ready: %q %v", line, err)
	}
	captured := readProcessState(cmd.Process.Pid)
	if captured.Err != nil || captured.Birth == "" || captured.PPID != os.Getpid() || captured.PGID <= 0 {
		t.Fatalf("incomplete native ownership precondition: %+v", captured)
	}
	found, err := private([]Proc{{PID: cmd.Process.Pid, PPID: captured.PPID, Identity: captured}})
	if err != nil || len(found) != 1 {
		t.Fatalf("private classification failed: %+v %v", found, err)
	}
	one := found[0]
	unbound := one
	unbound.Identity.Birth = ""
	if err := signalIdentity(unbound, syscall.SIGSTOP); err == nil {
		t.Fatal("missing captured lifetime was accepted")
	}
	if state := readProcessState(one.PID); state.Dead || state.Stopped {
		t.Fatal("incomplete capture signalled the private process")
	}
	if err := signalIdentity(one, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if err := waitStopped(ctx, one); err != nil {
		t.Fatal(err)
	}
	if err := signalIdentity(one, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(stdin, "still-owned"); err != nil {
		t.Fatal(err)
	}
	if line, err := reader.ReadString('\n'); err != nil || line != "still-owned\n" {
		t.Fatalf("private process did not resume: %q %v", line, err)
	}
}
