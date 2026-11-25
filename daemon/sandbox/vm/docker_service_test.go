package vm

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedDockerScriptsParse(t *testing.T) {
	t.Parallel()
	for _, script := range []string{ManagedDockerContractScript(), ManagedDockerReadinessScript(true), ManagedDockerReadinessScript(false)} {
		// The guest runs these through /bin/sh -c, not bash.
		cmd := exec.CommandContext(t.Context(), "sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script syntax: %v: %s", err, out)
		}
	}
}

func TestManagedDockerRefusesUnsupportedImageBeforeServiceExec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ contract, base, want string }{
		{"1", ManagedSandboxBaseVersion, "managed contract must be 2"},
		// A patch of the base keeps the contract; only an absent version is refused.
		{ManagedSandboxContractVersion, "", "base version missing"},
		{"", "", "managed contract must be 2"},
	} {
		root := t.TempDir()
		for name, value := range map[string]string{"contract": tc.contract, "base-version": tc.base} {
			if value == "" && name == "base-version" {
				// An absent file is the missing version; an empty line is not.
				continue
			}
			if err := os.WriteFile(filepath.Join(root, name), []byte(value+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Real files and shell; rejection occurs before any service is invoked.
		script := strings.ReplaceAll(ManagedDockerContractScript(), "/etc/distributed-sandbox", root)
		cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), tc.want) {
			t.Fatalf("unsupported image: err=%v output=%s", err, out)
		}
	}
}

// The contract script prints the guest's base version, and the parser reads it
// out of real script output — run against real files and a real shell, the way
// the guest runs it. Output without the line is no answer rather than a wrong
// one.
func TestTheContractScriptReportsTheGuestsBaseVersion(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for name, value := range map[string]string{
		"contract": ManagedSandboxContractVersion, "base-version": "2.4.7",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Everything between reading the version and printing it needs a guest —
	// systemd, dockerd, the managed executables — so the lines under test are
	// taken out of the real script and run on their own: the read, its
	// refusal, and the print.
	script := strings.ReplaceAll(ManagedDockerContractScript(), "/etc/distributed-sandbox", root)
	kept := []string{}
	for line := range strings.SplitSeq(script, "\n") {
		if strings.HasPrefix(line, "set -eu") || strings.HasPrefix(line, "fail()") ||
			strings.HasPrefix(line, "base=") || strings.HasPrefix(line, `[ -n "$base" ]`) ||
			strings.HasPrefix(line, "echo \"distributed-base-version=") {
			kept = append(kept, line)
		}
	}
	if len(kept) != 5 {
		t.Fatalf("the contract script no longer reads and prints the base version: %v", kept)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", strings.Join(kept, "\n"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("contract script: %v: %s", err, out)
	}
	if got := ManagedSandboxGuestBaseVersion(string(out)); got != "2.4.7" {
		t.Errorf("base version = %q, want the guest's file", got)
	}
	if got := ManagedSandboxGuestBaseVersion("nothing of the sort\n"); got != "" {
		t.Errorf("base version = %q, want no answer", got)
	}
}

func TestManagedDockerImageAndNodeContractAgree(t *testing.T) {
	t.Parallel()
	image := filepath.Join("..", "..", "..", "packaging", "sandbox-image")
	for name, want := range map[string]string{
		"VERSION": ManagedSandboxBaseVersion,
		"rootfs/etc/distributed-sandbox/contract": ManagedSandboxContractVersion,
	} {
		data, err := os.ReadFile(filepath.Join(image, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(data)) != want {
			t.Fatalf("image %s=%q; node requires %q", name, data, want)
		}
	}
	for _, enabled := range []bool{false, true} {
		mode := DockerInitArgument(enabled)
		want := "off"
		if enabled {
			want = "on"
		}
		if mode != want {
			t.Fatalf("init argument = %q, want %q", mode, want)
		}
		script := ManagedDockerReadinessScript(enabled)
		if !strings.HasSuffix(script, "distributed-docker-check "+mode+"\n") {
			t.Fatal("readiness differs from boot mode")
		}
		// The control socket wait sits between the contract and the check, so
		// a fresh boot's systemctl never runs before PID 1 can answer it.
		wait, check := strings.Index(script, "/run/systemd/private"), strings.Index(script, "exec /usr/local/libexec/distributed-docker-check")
		if wait < 0 || wait > check {
			t.Fatal("readiness does not wait for systemd's control socket before the check")
		}
	}
}

func TestManagedDockerContractScriptIsTheEmbeddedFile(t *testing.T) {
	t.Parallel()
	// check.sh runs this very file inside the candidate image; one source only.
	data, err := os.ReadFile("managed_contract.sh")
	if err != nil {
		t.Fatal(err)
	}
	if ManagedDockerContractScript() != string(data) {
		t.Fatal("contract script differs from managed_contract.sh")
	}
	for _, want := range []string{
		"= '" + ManagedSandboxContractVersion + "'",
		ManagedSandboxInit,
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("managed_contract.sh does not carry %q", want)
		}
	}
}

func TestDockerHealthReasonKeepsTheCauseWithinTheStoredBound(t *testing.T) {
	t.Parallel()
	// hubd refuses an observation whose reason exceeds 1 KiB, so the node must
	// never send one: the tail is kept, because that is where the cause is.
	long := strings.Repeat("a", DockerHealthReasonLimit) + "no space left on device"
	reason := DockerHealthReason(errors.New(long))
	if len(reason) != DockerHealthReasonLimit {
		t.Fatalf("reason is %d bytes, want %d", len(reason), DockerHealthReasonLimit)
	}
	if !strings.HasSuffix(reason, "no space left on device") {
		t.Fatalf("reason dropped the cause: %q", reason)
	}
	short := DockerHealthReason(errors.New("docker readiness: services inactive"))
	if short != "docker readiness: services inactive" {
		t.Fatalf("short reason = %q", short)
	}
}

// The wait, run for real: a shell polls a real unix socket that appears while
// it waits, and only then reaches what follows; with no socket it gives up
// with its own message rather than falling through to systemctl.
func TestManagedSystemdWaitRunsOnlyOnceTheSocketExists(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "private")
	wait := strings.ReplaceAll(managedSystemdWait, "/run/systemd/private", socket)

	cmd := exec.CommandContext(t.Context(), "sh", "-c", wait+"echo reached\n")
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := cmd.Wait(); err != nil || strings.TrimSpace(out.String()) != "reached" {
		t.Fatalf("wait with the socket present: %v: %q", err, out.String())
	}

	// Absent: the bound is shortened to three polls so the refusal is observed
	// in well under a second.
	absent := strings.ReplaceAll(wait, socket, filepath.Join(dir, "never"))
	shortened := strings.Replace(absent, `-le 300`, `-le 3`, 1)
	if shortened == absent {
		t.Fatal("the wait's bound moved; shorten it here too or this test waits the full 30 seconds")
	}
	absent = shortened
	refused, err := exec.CommandContext(t.Context(), "sh", "-c", absent+"echo reached\n").CombinedOutput()
	if err == nil || strings.Contains(string(refused), "reached") ||
		!strings.Contains(string(refused), "systemd control socket absent") {
		t.Fatalf("wait without the socket: %v: %q", err, refused)
	}
}
