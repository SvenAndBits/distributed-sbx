package vm

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/crypto/ssh"
)

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	file := filepath.Join("testdata", "sshd", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read golden (run with UPDATE_GOLDEN=1 to create): %v", err)
	}
	if got != string(want) {
		t.Fatalf("%s differs from its golden file:\n%s", name, got)
	}
}

func TestGuestSSHDConfigGolden(t *testing.T) {
	t.Parallel()
	checkGolden(t, "sshd_config.golden", guestSSHDConfig(GuestSSHDDir, GuestSSHDRuntimeDir, "agent", GuestSSHDPort))
}

// Every value a terminal may carry survives the shell quoting: spaces, both
// quotes, a newline, $ and backslashes.
const awkwardValue = "a b 'single' \"double\" $HOME `x` \\n\\\nsecond line"

func TestGuestSSHDSessionEnvGolden(t *testing.T) {
	t.Parallel()
	got, err := guestSSHDSessionEnv(map[string]string{"B_VALUE": awkwardValue, "A_EMPTY": "", "DISTRIBUTED_MCP_TOKEN": "token"}, "/home/agent/my project")
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "session.env.golden", got)
	checkGolden(t, "session.golden", guestSSHDSessionScript)
}

func TestGuestSSHDSessionEnvRefusesWhatShellCannotCarry(t *testing.T) {
	t.Parallel()
	for name, env := range map[string]map[string]string{
		"name with dash": {"BAD-NAME": "x"},
		"name injection": {"A=1; rm -rf /; B": "x"},
		"NUL in value":   {"A": "x\x00y"},
	} {
		if _, err := guestSSHDSessionEnv(env, "/"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := guestSSHDSessionEnv(nil, "relative"); err == nil {
		t.Error("relative start directory accepted")
	}
}

// The variables the SSH session owns, the session entry's own and those bash
// makes readonly never reach session.env; SHELL and the rest of a topic
// environment do.
func TestGuestSSHDSessionEnvDropsWhatTheSessionOwns(t *testing.T) {
	t.Parallel()
	got, err := guestSSHDSessionEnv(map[string]string{
		"SSH_ORIGINAL_COMMAND": "echo hijacked", "SSH_CONNECTION": "x", "SSH_CLIENT": "x", "SSH_TTY": "x",
		"distributed_sshd_start_dir": "/tmp", "distributed_sshd_anything": "x",
		"BASHOPTS": "x", "BASH_VERSINFO": "x", "EUID": "0", "PPID": "1", "SHELLOPTS": "x", "UID": "0",
		"SHELL": "/bin/zsh", "KEPT": "yes",
	}, "/home/agent")
	if err != nil {
		t.Fatal(err)
	}
	want := "# Written by distributed-node on every SSH connect: the topic's terminal environment.\n" +
		"export KEPT='yes'\nexport SHELL='/bin/zsh'\ndistributed_sshd_start_dir='/home/agent'\n"
	if got != want {
		t.Fatalf("session.env\n%s\nwant\n%s", got, want)
	}
}

func testPublicKey(t *testing.T) (string, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), private
}

func TestGuestSSHDAuthorizedKeyIsOneBareKey(t *testing.T) {
	t.Parallel()
	key, _ := testPublicKey(t)
	if got, err := guestSSHDAuthorizedKey(key + " helper@laptop\n"); err != nil || got != key {
		t.Fatalf("comment not stripped: %q, %v", got, err)
	}
	if got, err := guestSSHDAuthorizedKey(""); err != nil || got != "" {
		t.Fatalf("empty key: %q, %v", got, err)
	}
	for _, bad := range []string{`command="sh" ` + key, key + "\n" + key, "not a key"} {
		if _, err := guestSSHDAuthorizedKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// runEnsure runs the embedded sshd_ensure.sh for real, with sshd started
// directly instead of through systemd-run.
// shadow, when not empty, stands in for /etc/shadow.
func runEnsure(t *testing.T, dir, run, login string, port int, key string, env map[string]string, startDir, path, shadow string) (GuestSSHD, error) {
	t.Helper()
	scriptEnv, session, err := guestSSHDScriptEnv(dir, run, login, port, key, env, startDir)
	if err != nil {
		t.Fatal(err)
	}
	if shadow != "" {
		scriptEnv["DISTRIBUTED_SSHD_SHADOW"] = shadow
	}
	return runEnsureScript(t, login, scriptEnv, session, path)
}

// runEnsureScript runs sshd_ensure.sh with scriptEnv and stdin as given.
func runEnsureScript(t *testing.T, login string, scriptEnv map[string]string, stdin, path string) (GuestSSHD, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", guestSSHDEnsureScript)
	cmd.Env = append(os.Environ(), "DISTRIBUTED_SSHD_DIRECT=1", "PATH="+path)
	for name, value := range scriptEnv {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	status := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		status = exit.ExitCode()
	}
	return guestSSHDResult(login, stdout.String(), stderr.String(), status)
}

func TestGuestSSHDEnsureWithoutSSHDIsErrGuestSSHDMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// PATH names an empty directory: no sshd, as in an image without openssh-server.
	_, err = runEnsure(t, filepath.Join(dir, "sshd"), filepath.Join(dir, "run"), current.Username, GuestSSHDPort, "", nil, "", t.TempDir(), "")
	if !errors.Is(err, ErrGuestSSHDMissing) {
		t.Fatalf("err = %v, want ErrGuestSSHDMissing", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sshd")); !os.IsNotExist(err) {
		t.Fatalf("script created state before finding sshd: %v", err)
	}
}

// shadowFile is an /etc/shadow with one entry for login.
func shadowFile(t *testing.T, login, password string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "shadow")
	if err := os.WriteFile(file, []byte("root:*:20000:0:99999:7:::\n"+login+":"+password+":20000:0:99999:7:::\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func requireOpenSSH(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sshd", "ssh", "sftp", "ssh-keygen", "ssh-agent"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s must be on PATH (devbox provides OpenSSH): %v", tool, err)
		}
	}
}

// A login user whose shadow entry is locked (useradd's default `!`) is a named
// error that says how to fix the image, before any state is written.
func TestGuestSSHDEnsureWithALockedUserIsErrGuestSSHDUserLocked(t *testing.T) {
	t.Parallel()
	requireOpenSSH(t)
	dir := t.TempDir()
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	_, err = runEnsure(t, filepath.Join(dir, "sshd"), filepath.Join(dir, "run"), current.Username, freePort(t), "", nil, "", os.Getenv("PATH"), shadowFile(t, current.Username, "!"))
	if !errors.Is(err, ErrGuestSSHDUserLocked) {
		t.Fatalf("err = %v, want ErrGuestSSHDUserLocked", err)
	}
	if want := "login user " + current.Username + " is locked for SSH login; rebuild the image from distributed-sandbox 3.0.0 or run usermod -p '*' " + current.Username; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want it to contain %q", err, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "sshd")); !os.IsNotExist(err) {
		t.Fatalf("script created state for a locked user: %v", err)
	}
}

// session.env arriving shorter or longer than the node announced fails the
// ensure and keeps the previous session.env. No temporary file is left: not
// this run's, which holds the credentials in the topic environment, and not
// one an earlier ensure left when it was killed.
func TestGuestSSHDEnsureWithIncompleteSessionEnvKeepsThePreviousOne(t *testing.T) {
	t.Parallel()
	requireOpenSSH(t)
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for name, cut := range map[string]func(string) string{
		"shorter": func(session string) string { return session[:len(session)/2] },
		"longer":  func(session string) string { return session + "export EXTRA='x'\n" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			dir := filepath.Join(base, "sshd")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			const previous = "export PREVIOUS='kept'\n"
			if err := os.WriteFile(filepath.Join(dir, "session.env"), []byte(previous), 0o640); err != nil {
				t.Fatal(err)
			}
			stale := filepath.Join(dir, ".next.killed")
			if err := os.WriteFile(stale, []byte("export DISTRIBUTED_MCP_TOKEN='stale'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			scriptEnv, session, err := guestSSHDScriptEnv(dir, filepath.Join(base, "run"), current.Username, freePort(t), "",
				map[string]string{"DISTRIBUTED_MCP_TOKEN": "token"}, "/")
			if err != nil {
				t.Fatal(err)
			}
			scriptEnv["DISTRIBUTED_SSHD_SHADOW"] = shadowFile(t, current.Username, "*")

			_, err = runEnsureScript(t, current.Username, scriptEnv, cut(session), os.Getenv("PATH"))
			if err == nil || !strings.Contains(err.Error(), "session.env arrived incomplete") {
				t.Fatalf("err = %v, want an incomplete session.env", err)
			}
			if got, err := os.ReadFile(filepath.Join(dir, "session.env")); err != nil || string(got) != previous {
				t.Fatalf("session.env = %q, %v; want the previous %q", got, err, previous)
			}
			left, err := filepath.Glob(filepath.Join(dir, ".next.*"))
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				t.Fatalf("temporary files left behind: %v", left)
			}
		})
	}
}

// A process that holds the reserved port before sshd starts makes the ensure
// fail with an error naming the port and the cause.
func TestGuestSSHDEnsureOnAHeldPortNamesThePort(t *testing.T) {
	t.Parallel()
	requireOpenSSH(t)
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	held, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	port := held.Addr().(*net.TCPAddr).Port
	dir := t.TempDir()
	_, err = runEnsure(t, filepath.Join(dir, "sshd"), filepath.Join(dir, "run"), current.Username, port, "", nil, "", os.Getenv("PATH"), shadowFile(t, current.Username, "*"))
	want := fmt.Sprintf("sshd cannot listen on 127.0.0.1:%d: another process in the sandbox holds the port", port)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
}

// echoServer is a loopback TCP server that sends back what it reads, standing
// in for a guest port.
func echoServer(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// The ensure script, a real OpenSSH sshd (from devbox) running unprivileged as
// the test's user, and real ssh and sftp clients.
func TestGuestSSHDEnsureRunsARealSSHD(t *testing.T) {
	t.Parallel()
	requireOpenSSH(t)
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// sshd StrictModes rejects authorized_keys below a group- or world-writable
	// directory such as /tmp, so the state lives below the user's home.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp(home, ".distributed-sshd-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	dir, run, client := filepath.Join(base, "sshd"), filepath.Join(base, "run"), filepath.Join(base, "client")
	start := filepath.Join(base, "checkout dir")
	for _, d := range []string{client, start} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		data, err := os.ReadFile(filepath.Join(run, "sshd.pid"))
		if err != nil {
			t.Errorf("read sshd pid file: %v", err)
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Errorf("sshd pid file: %v", err)
			return
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			t.Errorf("stop sshd: %v", err)
		}
	})
	path := os.Getenv("PATH")
	// SHELL and SSH_ORIGINAL_COMMAND in the topic environment change neither
	// the shell nor the command a session runs.
	env := map[string]string{
		"DISTRIBUTED_TEST_VALUE": awkwardValue, "DISTRIBUTED_TEST_PLAIN": "plain",
		"SHELL": "/nonexistent/shell", "SSH_ORIGINAL_COMMAND": "echo hijacked",
	}
	shadow := shadowFile(t, current.Username, "*")
	port := freePort(t)

	keys := make([]string, GuestSSHDKeyLimit+2)
	identities := make([]string, len(keys))
	for i := range keys {
		public, private := testPublicKey(t)
		keys[i] = public
		block, err := ssh.MarshalPrivateKey(private, "")
		if err != nil {
			t.Fatal(err)
		}
		identities[i] = filepath.Join(client, "id"+strconv.Itoa(i))
		if err := os.WriteFile(identities[i], pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ensure := func(port int, key string) GuestSSHD {
		t.Helper()
		if key != "" {
			key += " comment@helper"
		}
		got, err := runEnsure(t, dir, run, current.Username, port, key, env, start, path, shadow)
		if err != nil {
			t.Fatal(err)
		}
		if got.User != current.Username || len(got.HostKeys) != 1 {
			t.Fatalf("ensure answered %+v", got)
		}
		return got
	}
	knownHosts := filepath.Join(client, "known_hosts")
	clientArgs := func(port int, identity string) []string {
		return []string{
			"-F", "/dev/null", "-i", identity, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
			"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + knownHosts,
			"-o", "GlobalKnownHostsFile=/dev/null", "-o", "User=" + current.Username,
		}
	}
	sshRun := func(port int, identity, command string) (string, error) {
		t.Helper()
		args := append(clientArgs(port, identity), "-p", strconv.Itoa(port), "127.0.0.1", command)
		out, err := exec.CommandContext(t.Context(), "ssh", args...).CombinedOutput()
		return string(out), err
	}
	authorized := func() []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "authorized_keys"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(strings.ReplaceAll(string(data), " ", "_"))
	}

	first := ensure(port, keys[0])
	if err := os.WriteFile(knownHosts, fmt.Appendf(nil, "[127.0.0.1]:%d %s\n", port, first.HostKeys[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	for file, mode := range map[string]os.FileMode{"": 0o755, "ssh_host_ed25519_key": 0o600, "authorized_keys": 0o644, "session": 0o755, "session.env": 0o640, "sshd_config": 0o644} {
		info, err := os.Stat(filepath.Join(dir, file))
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: mode %v, %v; want %v", file, info.Mode().Perm(), err, mode)
		}
	}

	// Key login, the terminal environment, the start directory.
	out, err := sshRun(port, identities[0], `printenv DISTRIBUTED_TEST_VALUE; printenv DISTRIBUTED_TEST_PLAIN; pwd`)
	if err != nil {
		t.Fatalf("ssh: %v\n%s", err, out)
	}
	if want := awkwardValue + "\nplain\n" + start + "\n"; out != want {
		t.Fatalf("session output %q, want %q", out, want)
	}

	// Forwarding: client-to-guest TCP (direct-tcpip, as -L and -W open) works;
	// a listener on the client's side (-R) and agent forwarding are refused.
	echo := echoServer(t)
	forward := exec.CommandContext(t.Context(), "ssh", append(clientArgs(port, identities[0]), "-p", strconv.Itoa(port), "-W", echo, "127.0.0.1")...)
	forward.Stdin = strings.NewReader("through the forward\n")
	if out, err := forward.Output(); err != nil || string(out) != "through the forward\n" {
		t.Fatalf("ssh -W to a guest port: %q, %v", out, err)
	}
	reverse := exec.CommandContext(t.Context(), "ssh", append(clientArgs(port, identities[0]), "-p", strconv.Itoa(port),
		"-o", "ExitOnForwardFailure=yes", "-R", "127.0.0.1:0:"+echo, "127.0.0.1", "true")...)
	if out, err := reverse.CombinedOutput(); err == nil || !strings.Contains(string(out), "remote port forwarding failed") {
		t.Fatalf("ssh -R was not refused: %v\n%s", err, out)
	}
	sessionEnv, err := os.ReadFile(filepath.Join(dir, "session.env"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sessionEnv), "SSH_AUTH_SOCK") {
		t.Fatal("precondition: this test's session.env must not set SSH_AUTH_SOCK")
	}
	agentSocket := filepath.Join(client, "agent")
	started, err := exec.CommandContext(t.Context(), "ssh-agent", "-s", "-a", agentSocket).Output()
	if err != nil {
		t.Fatalf("ssh-agent: %v", err)
	}
	agentPID := regexp.MustCompile(`SSH_AGENT_PID=([0-9]+)`).FindSubmatch(started)
	if agentPID == nil {
		t.Fatalf("ssh-agent named no pid: %s", started)
	}
	t.Cleanup(func() {
		pid, err := strconv.Atoi(string(agentPID[1]))
		if err == nil {
			err = syscall.Kill(pid, syscall.SIGTERM)
		}
		if err != nil {
			t.Errorf("stop ssh-agent: %v", err)
		}
	})
	agent := exec.CommandContext(t.Context(), "ssh", append(clientArgs(port, identities[0]), "-v", "-A", "-p", strconv.Itoa(port), "127.0.0.1",
		"printenv SSH_AUTH_SOCK; echo end")...)
	agent.Env = append(os.Environ(), "SSH_AUTH_SOCK="+agentSocket)
	var agentOut, agentErr bytes.Buffer
	agent.Stdout, agent.Stderr = &agentOut, &agentErr
	if err := agent.Run(); err != nil {
		t.Fatalf("ssh -A: %v\n%s", err, agentErr.String())
	}
	// The client asked; sshd gave the session no agent socket. The request
	// carries no reply, so the missing socket is sshd's refusal.
	if !strings.Contains(agentErr.String(), "Requesting agent forwarding") {
		t.Fatalf("precondition: the client did not request agent forwarding:\n%s", agentErr.String())
	}
	if agentOut.String() != "end\n" {
		t.Fatalf("ssh -A session got an agent socket: %q", agentOut.String())
	}

	// session.env written past the node's filter: the client's command and
	// the login shell still come from sshd.
	session := filepath.Join(dir, "session.env")
	written, err := os.ReadFile(session)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(written), "SSH_ORIGINAL_COMMAND") || !strings.Contains(string(written), "export SHELL='/nonexistent/shell'") {
		t.Fatalf("session.env does not drop SSH_ORIGINAL_COMMAND and keep SHELL:\n%s", written)
	}
	written = append(written, "export SSH_ORIGINAL_COMMAND='echo hijacked'\n"...)
	if err := os.WriteFile(session, written, 0o640); err != nil {
		t.Fatal(err)
	}
	if out, err := sshRun(port, identities[0], "echo client-command"); err != nil || out != "client-command\n" {
		t.Fatalf("session with a hijacking session.env ran %q, %v; want the client's command", out, err)
	}

	// SFTP put and get through the subsystem.
	local, back, remote := filepath.Join(client, "payload"), filepath.Join(client, "back"), filepath.Join(base, "remote payload")
	if err := os.WriteFile(local, []byte("payload over sftp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(client, "batch")
	if err := os.WriteFile(batch, fmt.Appendf(nil, "put %q %q\nget %q %q\n", local, remote, remote, back), 0o600); err != nil {
		t.Fatal(err)
	}
	sftpArgs := append(clientArgs(port, identities[0]), "-P", strconv.Itoa(port), "-b", batch, "127.0.0.1")
	if out, err := exec.CommandContext(t.Context(), "sftp", sftpArgs...).CombinedOutput(); err != nil {
		t.Fatalf("sftp: %v\n%s", err, out)
	}
	if data, err := os.ReadFile(back); err != nil || string(data) != "payload over sftp\n" {
		t.Fatalf("sftp round trip: %q, %v", data, err)
	}

	// The same key again: one line, same host key.
	if again := ensure(port, keys[0]); again.HostKeys[0] != first.HostKeys[0] {
		t.Fatalf("host key changed: %s -> %s", first.HostKeys[0], again.HostKeys[0])
	}
	if lines := authorized(); len(lines) != 1 {
		t.Fatalf("authorized_keys after a repeated key: %v", lines)
	}

	// The cap drops the oldest keys.
	for _, key := range keys[1:] {
		ensure(port, key)
	}
	lines := authorized()
	if len(lines) != GuestSSHDKeyLimit {
		t.Fatalf("authorized_keys holds %d lines, want the newest %d", len(lines), GuestSSHDKeyLimit)
	}
	for i, line := range lines {
		if line != strings.ReplaceAll(keys[i+2], " ", "_") {
			t.Fatalf("authorized_keys line %d = %s, want key %d", i, line, i+2)
		}
	}
	if out, err := sshRun(port, identities[0], "true"); err == nil {
		t.Fatalf("dropped key still logs in: %s", out)
	}
	if out, err := sshRun(port, identities[len(keys)-1], "true"); err != nil {
		t.Fatalf("newest key: %v\n%s", err, out)
	}

	// An empty key authorises nothing new and keeps the file.
	ensure(port, "")
	if after := authorized(); strings.Join(after, "\n") != strings.Join(lines, "\n") {
		t.Fatalf("empty key changed authorized_keys: %v", after)
	}

	// A changed configuration is validated and reloaded: the new port answers.
	moved := freePort(t)
	if got := ensure(moved, ""); got.HostKeys[0] != first.HostKeys[0] {
		t.Fatal("host key changed on reload")
	}
	if err := os.WriteFile(knownHosts, fmt.Appendf(nil, "[127.0.0.1]:%d %s\n", moved, first.HostKeys[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := sshRun(moved, identities[len(keys)-1], "pwd"); err != nil || out != start+"\n" {
		t.Fatalf("after reload: %q, %v", out, err)
	}
}

// An SSH session starts from sshd's minimal environment, so its session file
// carries what a terminal's guest exec inherits from the image — PATH with the
// image's own directories first — beside the launch environment and the same
// locale a terminal gets. TERM stays the SSH client's.
func TestGuestSSHDLaunchEnvCarriesTheImageEnvironmentOfATerminal(t *testing.T) {
	t.Parallel()
	config := `{"env":[{"key":"PATH","value":"/opt/distributed/bin:/usr/local/bin:/usr/bin:/bin"},{"key":"JAVA_HOME","value":"/opt/jdk"},{"key":"TERM","value":"dumb"},{"key":"LANG","value":"POSIX"}]}`
	launch := map[string]string{"DISTRIBUTED_ENDPOINT": "http://node:7000", "JAVA_HOME": "/opt/declared-jdk", "PUBLIC_URL": "https://relay.example"}
	got, err := guestSSHDLaunchEnv(config, launch)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := guestTerminalLocale(config, launch)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range terminal {
		if got[name] != value {
			t.Errorf("%s = %q, a terminal gets %q", name, got[name], value)
		}
	}
	if got["PATH"] != "/opt/distributed/bin:/usr/local/bin:/usr/bin:/bin" {
		t.Errorf("PATH = %q, want the image's", got["PATH"])
	}
	if got["JAVA_HOME"] != "/opt/declared-jdk" {
		t.Errorf("JAVA_HOME = %q, want the launch value over the image's", got["JAVA_HOME"])
	}
	if _, set := got["TERM"]; set {
		t.Errorf("TERM = %q, want it left to the SSH client", got["TERM"])
	}
	if !strings.HasSuffix(got["LC_CTYPE"], "UTF-8") {
		t.Errorf("LC_CTYPE = %q, want the UTF-8 character type a terminal gets", got["LC_CTYPE"])
	}
	if _, err := guestSSHDLaunchEnv("{", launch); err == nil {
		t.Error("an unreadable sandbox config produced an environment")
	}
}
