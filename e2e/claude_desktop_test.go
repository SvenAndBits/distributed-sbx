package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/claudedesktop"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// distributed-claude-desktop end to end: the built helper logs in to hubd's
// real API, its sync process writes the SSH configuration and Claude
// Desktop's settings, and the real OpenSSH ssh and sftp clients reach a real
// sshd through `connect`, hubd's sshd routes, the tunnel-probe process and
// the node's API. The sshd, run unprivileged as the test's user, stands in
// for the guest's: the node's guest seam starts nothing and relays to it.

const (
	desktopTopic        = "tpc_e2e_desktop"
	desktopStoppedTopic = "tpc_e2e_desktop_stopped"
	desktopPassword     = "e2e desktop password"
)

// desktopGuest is the node's sandbox with the guest sshd seams: ensuring
// sshd authorises the key in the stand-in sshd's authorized_keys and answers
// its current host key; the relay dials the stand-in.
type desktopGuest struct {
	nodetest.ReadySandbox
	sshd *standInSSHD
}

func (g desktopGuest) EnsureGuestSSHD(_ context.Context, _ string, _ uint64, key string, _ map[string]string, _ string) (vm.GuestSSHD, error) {
	if err := os.WriteFile(g.sshd.authorizedKeys(), []byte(key+"\n"), 0o600); err != nil {
		return vm.GuestSSHD{}, err
	}
	hostKey, err := os.ReadFile(g.sshd.hostKey() + ".pub")
	if err != nil {
		return vm.GuestSSHD{}, err
	}
	fields := strings.Fields(string(hostKey))
	return vm.GuestSSHD{User: g.sshd.user, HostKeys: []string{fields[0] + " " + fields[1]}}, nil
}

func (g desktopGuest) GuestRelay(string, uint64) (vm.RelayTarget, bool) {
	return loopbackRelay{address: g.sshd.address()}, true
}

// standInSSHD is a real OpenSSH sshd for the test's user on a loopback port.
type standInSSHD struct {
	t    *testing.T
	dir  string
	user string
	port int
	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
}

func (s *standInSSHD) hostKey() string        { return filepath.Join(s.dir, "ssh_host_ed25519_key") }
func (s *standInSSHD) authorizedKeys() string { return filepath.Join(s.dir, "authorized_keys") }
func (s *standInSSHD) address() string        { return "127.0.0.1:" + strconv.Itoa(s.port) }

// start generates a new host key and runs sshd with it.
func (s *standInSSHD) start() {
	s.t.Helper()
	for _, file := range []string{s.hostKey(), s.hostKey() + ".pub"} {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.t.Fatal(err)
		}
	}
	if out, err := exec.CommandContext(s.t.Context(), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", s.hostKey()).CombinedOutput(); err != nil {
		s.t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	config := filepath.Join(s.dir, "sshd_config")
	if err := os.WriteFile(config, fmt.Appendf(nil, `ListenAddress 127.0.0.1
Port %d
HostKey %s
PidFile %s
AuthorizedKeysFile %s
AllowUsers %s
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
Subsystem sftp internal-sftp
`, s.port, s.hostKey(), filepath.Join(s.dir, "sshd.pid"), s.authorizedKeys(), s.user), 0o600); err != nil {
		s.t.Fatal(err)
	}
	// sshd re-executes itself and wants its absolute path.
	binary, err := exec.LookPath("sshd")
	if err != nil {
		s.t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command(binary, "-D", "-e", "-f", config) //nolint:gosec,noctx // stopped by stop or the test's cleanup
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	s.mu.Lock()
	s.cmd, s.done = cmd, done
	s.mu.Unlock()
	waitFor(s.t, "sshd to listen", func() bool {
		select {
		case <-done:
			s.t.Fatalf("sshd exited:\n%s", log.String())
		default:
		}
		conn, err := (&net.Dialer{}).DialContext(s.t.Context(), "tcp", s.address())
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
}

// stop ends sshd and waits for it.
func (s *standInSSHD) stop() {
	s.mu.Lock()
	cmd, done := s.cmd, s.done
	s.mu.Unlock()
	if cmd == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	<-done
}

func TestClaudeDesktopHelperReachesATopicThroughTheHub(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"sshd", "ssh", "sftp", "ssh-keygen"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s must be on PATH (devbox provides OpenSSH): %v", tool, err)
		}
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	// sshd's StrictModes refuses an authorized_keys below a world-writable
	// directory such as /tmp, so its files live below the user's home.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	sshdDir, err := os.MkdirTemp(home, ".distributed-desktop-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sshdDir) })
	sshd := &standInSSHD{t: t, dir: sshdDir, user: current.Username, port: freeLoopbackPort(t)}
	sshd.start()
	t.Cleanup(sshd.stop)

	// The node with one prepared topic; hubd also knows a second topic the
	// node has not prepared, as a stopped one.
	n := sshdNode(t, root, desktopGuest{sshd: sshd}, desktopTopic, quiet)
	hub, db, nodeID := sshdHub(t, root, n, quiet)
	hash, err := auth.HashPassword(desktopPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOperatorPassword(t.Context(), hash); err != nil {
		t.Fatal(err)
	}
	for id, name := range map[string]string{desktopTopic: "Desktop topic", desktopStoppedTopic: "Stopped topic"} {
		if _, err := db.CreateTopicLifecycle(t.Context(), store.Topic{
			ID: id, NodeID: nodeID, Name: name, NameSource: store.NameUser,
		}, store.NewID("opn"), store.ExecutionProfile{}); err != nil {
			t.Fatal(err)
		}
	}

	// The helper, built, with a home of its own that has ~/.claude and no
	// ~/.ssh.
	helper := filepath.Join(root, "bin", "distributed-claude-desktop")
	build(t, "./claudedesktop/cmd/distributed-claude-desktop", helper)
	helperHome := t.TempDir()
	if err := os.Mkdir(filepath.Join(helperHome, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	paths := claudedesktop.Paths{Home: helperHome, State: filepath.Join(helperHome, ".config", "distributed", "claude-desktop")}
	env := []string{"HOME=" + helperHome, "PATH=" + os.Getenv("PATH")}
	helperRun := func(stdin string, args ...string) (string, string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), helper, args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}

	if out, errOut, err := helperRun(desktopPassword+"\n", "login", "--hub", hub.URL); err != nil {
		t.Fatalf("login: %v\n%s%s", err, out, errOut)
	}
	if _, err := os.Stat(paths.UserSSHConfig()); err != nil {
		t.Fatalf("login wrote no ~/.ssh/config: %v", err)
	}

	syncCmd := exec.CommandContext(t.Context(), helper, "sync")
	syncCmd.Env = env
	var syncLog lockedBuffer
	syncCmd.Stdout, syncCmd.Stderr = &syncLog, &syncLog
	if err := syncCmd.Start(); err != nil {
		t.Fatal(err)
	}
	syncDone := make(chan struct{})
	go func() {
		_ = syncCmd.Wait()
		close(syncDone)
	}()
	stopSync := func() {
		_ = syncCmd.Process.Signal(syscall.SIGTERM)
		<-syncDone
	}
	t.Cleanup(stopSync)

	hubID := claudedesktop.HubID(hub.URL)
	alias, stoppedAlias := claudedesktop.Alias(hubID, desktopTopic), claudedesktop.Alias(hubID, desktopStoppedTopic)
	// One sync tick writes the SSH configuration first and Claude Desktop's
	// settings second, so the test waits for both before it reads either.
	waitFor(t, "sync to list both topics", func() bool {
		config, err := os.ReadFile(paths.SSHConfig())
		if err != nil || !strings.Contains(string(config), "Host "+alias+"\n") || !strings.Contains(string(config), "Host "+stoppedAlias+"\n") {
			return false
		}
		written, err := os.ReadFile(paths.Settings())
		return err == nil && strings.Contains(string(written), alias) && strings.Contains(string(written), stoppedAlias)
	})
	settings, err := os.ReadFile(paths.Settings())
	if err != nil {
		t.Fatalf("sync wrote no settings.json: %v\n%s", err, syncLog.String())
	}
	var listed struct {
		SSHConfigs []claudedesktop.Entry `json:"sshConfigs"`
	}
	if err := json.Unmarshal(settings, &listed); err != nil || len(listed.SSHConfigs) != 2 {
		t.Fatalf("settings.json: %v\n%s", err, settings)
	}

	// ssh and sftp read the operator's ~/.ssh/config, so they reach the
	// topics through the Include block login added.
	sshArgs := func(target string, extra ...string) []string {
		return append([]string{"-F", paths.UserSSHConfig(), "-o", "BatchMode=yes", target}, extra...)
	}
	sshRun := func(args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "ssh", args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// The first connect learns that the topic logs in as the test's user,
	// not the default image's agent, and says so; the next sync writes it.
	if current.Username != claudedesktop.DefaultUser {
		out, err := sshRun(sshArgs(alias, "echo", "ok")...)
		if err == nil || !strings.Contains(out, "logs in as "+current.Username+", not agent") {
			t.Fatalf("first connect as agent: %v\n%s", err, out)
		}
		waitFor(t, "sync to write the topic's user", func() bool {
			config, err := os.ReadFile(paths.SSHConfig())
			return err == nil && strings.Contains(string(config), "  User "+current.Username+"\n")
		})
	}

	if out, err := sshRun(sshArgs(alias, "echo", "ok")...); err != nil || out != "ok\n" {
		t.Fatalf("ssh %s echo ok: %v\n%s", alias, err, out)
	}

	// An SFTP put and get through the ProxyCommand.
	local, back, remote := filepath.Join(root, "payload"), filepath.Join(root, "back"), filepath.Join(sshdDir, "remote payload")
	payload := bytes.Repeat([]byte("payload over sftp through the hub\n"), 64<<10)
	if err := os.WriteFile(local, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(root, "batch")
	if err := os.WriteFile(batch, fmt.Appendf(nil, "put %q %q\nget %q %q\n", local, remote, remote, back), 0o600); err != nil {
		t.Fatal(err)
	}
	sftp := exec.CommandContext(t.Context(), "sftp", "-F", paths.UserSSHConfig(), "-o", "BatchMode=yes", "-b", batch, alias)
	sftp.Env = env
	if out, err := sftp.CombinedOutput(); err != nil {
		t.Fatalf("sftp: %v\n%s", err, out)
	}
	if got, err := os.ReadFile(back); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("sftp round trip: %d bytes, %v; want %d", len(got), err, len(payload))
	}

	// A new host key, as after Destroy & recreate: connect writes it before
	// ssh checks it, so ssh in batch mode connects without a prompt.
	sshd.stop()
	sshd.start()
	newKey, err := os.ReadFile(sshd.hostKey() + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := sshRun(sshArgs(alias, "echo", "again")...); err != nil || out != "again\n" {
		t.Fatalf("ssh after the host key changed: %v\n%s", err, out)
	}
	knownHosts, err := os.ReadFile(paths.KnownHosts())
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(newKey))
	if want := alias + " " + fields[0] + " " + fields[1] + "\n"; !strings.Contains(string(knownHosts), want) || strings.Count(string(knownHosts), alias+" ") != 1 {
		t.Fatalf("known_hosts:\n%s\nwant the one line %q", knownHosts, want)
	}

	// A topic that is not running fails with the helper's one line.
	out, err := sshRun(sshArgs(stoppedAlias, "true")...)
	if err == nil || !strings.Contains(out, "topic "+desktopStoppedTopic+" is not running: start it in the hub") {
		t.Fatalf("ssh to a stopped topic: %v\n%s", err, out)
	}

	// status, then logout, which leaves no trace in the helper's home.
	statusOut, statusErr, err := helperRun("", "status", "--json")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, statusErr)
	}
	var status struct {
		LoggedIn bool   `json:"loggedIn"`
		Hub      string `json:"hub"`
		Topics   int    `json:"topics"`
		Include  bool   `json:"include"`
	}
	if err := json.Unmarshal([]byte(statusOut), &status); err != nil || !status.LoggedIn || status.Hub != hub.URL || status.Topics != 2 || !status.Include {
		t.Fatalf("status: %v\n%s", err, statusOut)
	}
	stopSync()
	if out, errOut, err := helperRun("", "logout"); err != nil {
		t.Fatalf("logout: %v\n%s%s", err, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(helperHome, ".ssh")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("~/.ssh after logout: %v", err)
	}
	if settings, err := os.ReadFile(paths.Settings()); err != nil || strings.Contains(string(settings), claudedesktop.EntryPrefix(hubID)) {
		t.Fatalf("settings.json after logout: %v\n%s", err, settings)
	}
	if _, _, err := helperRun("", "status"); err == nil {
		t.Fatal("status after logout succeeded")
	}
}

// defectGuest is a sandbox whose image cannot run the guest sshd: ensuring
// it fails with err, as the VM manager does for such an image.
type defectGuest struct {
	nodetest.ReadySandbox
	err error
}

func (g defectGuest) EnsureGuestSSHD(context.Context, string, uint64, string, map[string]string, string) (vm.GuestSSHD, error) {
	return vm.GuestSSHD{}, g.err
}

// hubd answers 424 for both image defects, and 502 for an sshd that cannot
// listen; connect prints the cause the node named, through hubd and the
// tunnel, as one line rather than one fixed guess or the nested errors.
func TestClaudeDesktopConnectNamesTheImageDefect(t *testing.T) {
	t.Parallel()
	for name, defect := range map[string]struct {
		err  error
		want string
	}{
		"missing sshd": {
			err:  vm.ErrGuestSSHDMissing,
			want: "the sandbox image of topic " + desktopTopic + " cannot run the SSH server: sandbox image has no sshd; install openssh-server in the image\n",
		},
		"locked login user": {
			err:  vm.GuestSSHDUserLockedError{User: "agent"},
			want: "the sandbox image of topic " + desktopTopic + " cannot run the SSH server: the image's login user agent is locked for SSH login; rebuild the image from distributed-sandbox 3.0.0 or run usermod -p '*' agent in its Dockerfile\n",
		},
		// The ensure script's refusal as the VM manager returns it; the node
		// answers 500 and hubd 502, with the node's message nested.
		"held port": {
			err:  fmt.Errorf("start guest sshd: exit status 1: sshd cannot listen on 127.0.0.1:%d: another process in the sandbox holds the port", vm.GuestSSHDPort),
			want: fmt.Sprintf("the SSH server of topic %s cannot start: sshd cannot listen on 127.0.0.1:%d: another process in the sandbox holds the port\n", desktopTopic, vm.GuestSSHDPort),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
			n := sshdNode(t, root, defectGuest{err: defect.err}, desktopTopic, quiet)
			hub, db, nodeID := sshdHub(t, root, n, quiet)
			hash, err := auth.HashPassword(desktopPassword)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SetOperatorPassword(t.Context(), hash); err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateTopicLifecycle(t.Context(), store.Topic{
				ID: desktopTopic, NodeID: nodeID, Name: "Defect topic", NameSource: store.NameUser,
			}, store.NewID("opn"), store.ExecutionProfile{}); err != nil {
				t.Fatal(err)
			}

			helper := filepath.Join(root, "bin", "distributed-claude-desktop")
			build(t, "./claudedesktop/cmd/distributed-claude-desktop", helper)
			helperHome := t.TempDir()
			helperRun := func(stdin string, args ...string) (string, string, error) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), helper, args...)
				cmd.Env = []string{"HOME=" + helperHome, "PATH=" + os.Getenv("PATH")}
				cmd.Stdin = strings.NewReader(stdin)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				return stdout.String(), stderr.String(), err
			}
			if out, errOut, err := helperRun(desktopPassword+"\n", "login", "--hub", hub.URL); err != nil {
				t.Fatalf("login: %v\n%s%s", err, out, errOut)
			}
			out, errOut, err := helperRun("", "connect", "--user", "agent", desktopTopic)
			if err == nil || out != "" || !strings.HasSuffix(errOut, defect.want) {
				t.Fatalf("connect: %v\nstdout %q\nstderr %q\nwant stderr ending %q", err, out, errOut, defect.want)
			}
		})
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port //nolint:forcetypeassert // a TCP listener
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// lockedBuffer collects a child's output while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
