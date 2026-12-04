//go:build fleetopenssh && linux

package fleetproof_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/fleetagent"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Dropbear's stock -D option selects this exact authorized_keys directory. Its
// permissions check walks every ancestor, so /tmp (world-writable) cannot own
// the fixture. Use a fixture-owned runtime directory, never the operator's home,
// SSH configuration or the checkout's potentially group-writable directories.
func startDropbear(t *testing.T, ctx context.Context, public, baseline string) sshdFixture {
	t.Helper()
	version, err := exec.CommandContext(ctx, "dropbear", "-V").CombinedOutput()
	if err != nil || !strings.Contains(string(version), "Dropbear v2026.94") {
		t.Fatalf("Fleet unsupported-server proof requires devbox Dropbear 2026.94: %v\n%s", err, version)
	}
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		t.Fatal("XDG_RUNTIME_DIR is required for Dropbear's permission-safe temporary authorized_keys fixture")
	}
	dir, err := os.MkdirTemp(runtime, "fleet-dropbear-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "authorized_keys"), []byte(public+"\n"+baseline+"\n"))
	hostFile := filepath.Join(dir, "host")
	generated, err := exec.CommandContext(ctx, "dropbearkey", "-t", "ed25519", "-f", hostFile).CombinedOutput()
	if err != nil {
		t.Fatalf("generate Dropbear host key: %v\n%s", err, generated)
	}
	var host string
	for _, line := range strings.Split(string(generated), "\n") {
		if strings.HasPrefix(line, "ssh-ed25519 ") {
			key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			host = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		}
	}
	if host == "" {
		t.Fatal("dropbearkey did not emit its public host key")
	}
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "dropbear", "-F", "-E", "-s", "-j", "-k", "-m", "-r", hostFile, "-D", dir, "-P", filepath.Join(dir, "pid"), "-p", "127.0.0.1:"+strconv.Itoa(port))
	// Stock Dropbear emits this line after listensockets succeeds (svr-main.c).
	logs := startServer(t, ctx, cmd, "Not backgrounding")
	return sshdFixture{port: port, account: account.Username, hostKey: host, logs: logs}
}

// This stock agent is only the target's positive control. It holds a different
// fixture key in memory, never the Fleet credential. No private key is written,
// forwarded, imported into Fleet or supplied to an SSH client process.
func baselineAgent(t *testing.T, ctx context.Context, private []byte) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fleet-baseline-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	socket := fleet.TargetAgentPath(dir, "baseline")
	cmd := exec.CommandContext(ctx, "ssh-agent", "-D", "-a", socket)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics strings.Builder
	cmd.Stderr = &diagnostics
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		var exit *exec.ExitError
		if err := cmd.Wait(); err != nil && !errors.As(err, &exit) {
			t.Error(err)
		}
		if diagnostics.Len() != 0 {
			t.Logf("Baseline agent diagnostics: %s", diagnostics.String())
		}
	})
	const announcementLimit = 4096
	line, err := bufio.NewReader(io.LimitReader(stdout, announcementLimit)).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "SSH_AUTH_SOCK="+socket+";") {
		t.Fatalf("stock baseline agent did not announce its private socket: %v", err)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	key, err := ssh.ParseRawPrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.NewClient(conn).Add(agent.AddedKey{PrivateKey: key, Comment: "non-Fleet positive control"}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFleetOpenSSHRejectsUnsupportedServer(t *testing.T) {
	f := newFixture(t)
	targets, err := f.control.FleetConfig(f.ctx, topic, topicGeneration)
	if err != nil || len(targets) != 1 {
		t.Fatalf("Fleet public identity prerequisite: %v", err)
	}
	private, public := signingKey(t)
	f.server = startDropbear(t, f.ctx, targets[0].PublicKey, public)
	settings := f.machine.FleetMachineSettings
	settings.Port, settings.HostKey = f.server.port, f.server.hostKey
	if _, err := f.hub.Store.SaveFleetMachine(f.ctx, f.inventory(t).Revision, f.machine.ID, settings); err != nil {
		t.Fatal(err)
	}
	f.share(t, store.FleetAllow)
	targets, err = f.control.FleetConfig(f.ctx, topic, topicGeneration)
	if err != nil || len(targets) != 1 {
		t.Fatalf("live unsupported target prerequisite: %v", err)
	}
	// Retain the real per-machine Fleet listener while publishing the new
	// server's public host key/port. No proxy or alternative transport is added.
	directory, err := fleetagent.Publish(filepath.Dir(filepath.Dir(f.config)), f.agents, targets)
	if err != nil {
		t.Fatal(err)
	}
	f.config = filepath.Join(directory, "ssh_config")
	agents := baselineAgent(t, f.ctx, private)
	clear(private)
	baselineRoot, err := os.MkdirTemp("", "fleet-baseline-config-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(baselineRoot); err != nil {
			t.Error(err)
		}
	})
	baseline := targets[0]
	baseline.ID, baseline.PublicKey = "baseline", public
	directory, err = fleetagent.Publish(baselineRoot, agents, []fleet.Target{baseline})
	if err != nil {
		t.Fatal(err)
	}
	done := f.startWithConfig(t, filepath.Join(directory, "ssh_config"), "ssh", "", fleet.Alias("baseline"), "printf baseline-authenticated")
	if output := f.finish(t, done, true); output != "baseline-authenticated" {
		t.Fatalf("ordinary authentication positive control: %q", output)
	}
	done = f.start(t, "ssh", "", "-vvv", fleet.Alias(f.machine.ID), "printf forbidden")
	got := f.finishResult(t, done, false)
	debug := string(got.diagnostics)
	for _, observed := range []string{"remote software version dropbear_2026.94", "extension server-sig-algs", "bound agent to hostkey", "Server accepts key:", "sign_and_send_pubkey: using publickey with", "agent refused operation"} {
		if !strings.Contains(debug, observed) {
			t.Fatalf("unsupported-server refusal did not establish %s:\n%s", observed, debug)
		}
	}
	if strings.Contains(debug, "publickey-hostbound@openssh.com") {
		t.Fatal("negative fixture advertised hostbound authentication")
	}
	requests, err := f.hub.Store.FleetRequests(f.ctx)
	if err != nil || len(requests) != 0 {
		t.Fatalf("unsupported authentication created Fleet approval requests: %v (%d)", err, len(requests))
	}
	t.Log("Stock Dropbear accepted its baseline and the Fleet public key, but Fleet refused non-hostbound signing")
}
