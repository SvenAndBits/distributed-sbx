//go:build unix

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func TestExecCoordinatesJobStopsAndResumes(t *testing.T) {
	const (
		controlC = '\x03'
		controlZ = '\x1a'
	)
	for _, stop := range []string{"terminal", "wrapper-signal", "child-signal", "nonterminating-interrupt"} {
		t.Run(stop, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := fmt.Fprint(w, `{"profiles":[{"id":"pinned","name":"deploy","kind":"agent","gcp":{"serviceAccount":"deploy-agent@approved-project.iam.gserviceaccount.com"}}]}`); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
			t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			script := `interrupted=; trap 'interrupted=yes' INT; printf 'ready:%s\n' "$$"; `
			if stop == "nonterminating-interrupt" {
				// Bash can defer a trapped INT received just before read until that
				// read completes. Consume a separate empty line before acknowledging
				// the trap, so Ctrl+Z cannot flush the handshake's pending input.
				script += `while ! read -r value; do :; done
[[ -z $value && $interrupted == yes ]] || exit 1
printf 'interrupt-handled\n'
`
			}
			script += `while ! read -r value; do :; done; printf 'received:%s\n' "$value"`
			command := exec.CommandContext(ctx, executable, "-test.run=^TestCLIProcess$", "--", "exec", "deploy", "--", "bash", "-c", script)
			command.Env = append(os.Environ(), "VAULT_CLI_PROCESS=1")
			terminal, err := pty.Start(command)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = terminal.Close() }()
			finished := false
			child := 0
			defer func() {
				if !finished {
					// A failed assertion must not leave a stopped wrapper/child behind.
					if child != 0 {
						_ = syscall.Kill(-child, syscall.SIGKILL)
					}
					_ = command.Process.Kill()
					_ = command.Wait()
				}
			}()
			reader := bufio.NewReader(terminal)
			ready := terminalLine(t, reader)
			child, err = strconv.Atoi(strings.TrimPrefix(ready, "ready:"))
			if err != nil || child <= 0 {
				t.Fatalf("child did not reach ready: %q", ready)
			}
			group, err := unix.IoctlGetInt(int(terminal.Fd()), unix.TIOCGPGRP)
			if err != nil || group != child {
				t.Fatalf("child does not own foreground terminal: group=%d err=%v", group, err)
			}
			switch stop {
			case "wrapper-signal":
				err = command.Process.Signal(syscall.SIGTSTP)
			case "child-signal":
				err = syscall.Kill(-child, syscall.SIGSTOP)
			case "nonterminating-interrupt":
				if _, err := terminal.Write([]byte{controlC, '\n'}); err != nil {
					t.Fatal(err)
				}
				// Terminal Ctrl+C goes directly to the foreground child. A handler
				// that keeps running remains stoppable with Ctrl+Z, like a shell job.
				for {
					line := terminalLine(t, reader)
					if strings.HasSuffix(line, "interrupt-handled") {
						break
					}
					// The handshake's empty line can echo before the child's record.
					if line != "" && line != "^C" {
						t.Fatalf("child did not handle terminal interrupt: %q", line)
					}
				}
				_, err = terminal.Write([]byte{controlZ})
			default:
				_, err = terminal.Write([]byte{controlZ})
			}
			if err != nil {
				t.Fatal(err)
			}
			stoppedBy := waitForWrapperStop(t, command.Process.Pid)
			if stoppedBy != syscall.SIGSTOP {
				t.Fatalf("wrapper stopped before coordinating terminal ownership: %s", stoppedBy)
			}
			group, err = unix.IoctlGetInt(int(terminal.Fd()), unix.TIOCGPGRP)
			if err != nil || group != command.Process.Pid {
				t.Fatalf("stopped wrapper did not reclaim terminal: group=%d wrapper=%d child=%d stop=%s err=%v", group, command.Process.Pid, child, stoppedBy, err)
			}
			if err := command.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintln(terminal, "resumed input"); err != nil {
				t.Fatal(err)
			}
			for {
				line := terminalLine(t, reader)
				if strings.HasSuffix(line, "received:resumed input") {
					break
				}
			}
			err = command.Wait()
			finished = true
			if err != nil {
				t.Fatalf("resumed job failed: %v", err)
			}
		})
	}
}

func terminalLine(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read terminal line: %v; partial line: %q", err, line)
	}
	return strings.TrimRight(line, "\r\n")
}

func waitForWrapperStop(t *testing.T, pid int) syscall.Signal {
	t.Helper()
	for {
		var status syscall.WaitStatus
		_, err := syscall.Wait4(pid, &status, syscall.WUNTRACED, nil)
		// Resume the blocking wait when a caught signal interrupts the syscall.
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || !status.Stopped() {
			t.Fatalf("wrapper did not report a job stop: status=%v err=%v", status, err)
		}
		return status.StopSignal()
	}
}

func TestExecShellForegroundOwnership(t *testing.T) {
	testExecShellForegroundOwnership(t, false)
}

func TestExecRedirectedStdinControllingTerminal(t *testing.T) {
	testExecShellForegroundOwnership(t, true)
}

func testExecShellForegroundOwnership(t *testing.T, redirectedStdin bool) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprint(w, `{"profiles":[{"id":"pinned","name":"deploy","kind":"agent","gcp":{"serviceAccount":"deploy-agent@approved-project.iam.gserviceaccount.com"}}]}`); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISTRIBUTED_ENDPOINT", server.URL)
	t.Setenv("DISTRIBUTED_VAULT_TOKEN", "private-vault-bearer")
	t.Setenv("VAULT_CLI_PROCESS", "1")
	t.Setenv("VAULT_JOB_TEST_EXECUTABLE", executable)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wrapperInput, childInput, inputCheck string
	if redirectedStdin {
		wrapperInput, childInput = " </dev/null", " </dev/tty"
		inputCheck = `
  if [[ -t 0 || ! /dev/stdin -ef /dev/null ]]; then
    printf "stdin redirection was replaced\n" >&2
    exit 1
  fi
  printf "stdin:/dev/null\n"
`
	}
	// Bash owns this PTY and its job table. Its foreground wait and explicit
	// wait after bg are the synchronization points, not polling process state.
	// Records following terminal control input start a fresh line after its echo.
	script := `
printf 'shell:%s\n' "$$"
"$VAULT_JOB_TEST_EXECUTABLE" -test.run='^TestCLIProcess$' -- exec deploy -- bash -c '
  trap '\''printf "\nchild-continued:%s\n" "$$"'\'' CONT
  printf "child:%s:%s\n" "$$" "$PPID"
` + inputCheck + `  while ! read -r value` + childInput + `; do :; done
  printf "received:%s\n" "$value"
'` + wrapperInput + `
printf '\nstopped-wrapper:%s\n' "$(jobs -s -p %+)"
read -r action
bg %+
wait %+
printf '\nbackground-stopped-wrapper:%s\n' "$(jobs -s -p %+)"
read -r action
fg %+
printf '\nfinished-shell:%s\n' "$$"
read -r action
`
	command := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-i", "-c", script)
	terminal, err := pty.Start(command)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terminal.Close() }()
	finished := false
	child, wrapper := 0, 0
	defer func() {
		if !finished {
			if child != 0 {
				_ = syscall.Kill(-child, syscall.SIGKILL)
			}
			if wrapper != 0 {
				_ = syscall.Kill(-wrapper, syscall.SIGKILL)
			}
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	reader := bufio.NewReader(terminal)
	var transcript strings.Builder
	record := func(prefix string) string {
		t.Helper()
		for {
			line, err := reader.ReadString('\n')
			transcript.WriteString(line)
			if err != nil {
				t.Fatalf("waiting for %q: %v; terminal output:\n%s", prefix, err, transcript.String())
			}
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, prefix) {
				return strings.TrimPrefix(line, prefix)
			}
		}
	}
	foreground := func(expected int) {
		t.Helper()
		group, err := unix.IoctlGetInt(int(terminal.Fd()), unix.TIOCGPGRP)
		if err != nil || group != expected {
			t.Fatalf("foreground group=%d, want %d (shell=%d wrapper=%d child=%d): %v", group, expected, command.Process.Pid, wrapper, child, err)
		}
	}
	if shell := record("shell:"); shell != strconv.Itoa(command.Process.Pid) {
		t.Fatalf("PTY shell identity = %q", shell)
	}
	identities := strings.Split(record("child:"), ":")
	if len(identities) != 2 {
		t.Fatalf("missing child/wrapper identities: %q", identities)
	}
	child, err = strconv.Atoi(identities[0])
	if err != nil || child <= 0 {
		t.Fatalf("invalid child identity: %q", identities[0])
	}
	wrapper, err = strconv.Atoi(identities[1])
	if err != nil || wrapper <= 0 || wrapper == child || wrapper == command.Process.Pid {
		t.Fatalf("invalid wrapper identity: %q", identities[1])
	}
	for _, pid := range []int{command.Process.Pid, wrapper, child} {
		group, err := syscall.Getpgid(pid)
		if err != nil || group != pid {
			t.Fatalf("fixture needs distinct shell, wrapper and child groups: pid=%d group=%d err=%v", pid, group, err)
		}
	}
	if redirectedStdin {
		if input := record("stdin:"); input != "/dev/null" {
			t.Fatalf("child stdin was not preserved: %q", input)
		}
	}
	foreground(child)
	const controlZ = '\x1a'
	if _, err := terminal.Write([]byte{controlZ}); err != nil {
		t.Fatal(err)
	}
	if stopped := record("stopped-wrapper:"); stopped != strconv.Itoa(wrapper) {
		t.Fatalf("shell did not observe the wrapper job stopped: %q", stopped)
	}
	foreground(command.Process.Pid)
	if _, err := fmt.Fprintln(terminal, "background"); err != nil {
		t.Fatal(err)
	}
	if stopped := record("background-stopped-wrapper:"); stopped != strconv.Itoa(wrapper) {
		t.Fatalf("background stdin read did not stop the wrapper job: %q", stopped)
	}
	foreground(command.Process.Pid)
	if _, err := fmt.Fprintln(terminal, "foreground"); err != nil {
		t.Fatal(err)
	}
	if resumed := record("child-continued:"); resumed != strconv.Itoa(child) {
		t.Fatalf("fg did not resume the selected child: %q", resumed)
	}
	foreground(child)
	if _, err := fmt.Fprintln(terminal, "resumed input"); err != nil {
		t.Fatal(err)
	}
	if value := record("received:"); value != "resumed input" {
		t.Fatalf("resumed child lost terminal input: %q", value)
	}
	if shell := record("finished-shell:"); shell != strconv.Itoa(command.Process.Pid) {
		t.Fatalf("shell did not finish the foreground job: %q", shell)
	}
	foreground(command.Process.Pid)
	if _, err := fmt.Fprintln(terminal, "exit"); err != nil {
		t.Fatal(err)
	}
	err = command.Wait()
	finished = true
	if err != nil {
		t.Fatalf("job-control shell failed: %v", err)
	}
}
