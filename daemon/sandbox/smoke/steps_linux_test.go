//go:build sandboxvm && linux

package smoke

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// The steps only a Linux host runs. The guest TCP path's flow control is
// asserted against the guest kernel's own socket table, and managed SSH
// against the image's OpenSSH through the agent bridge, as their VM tests
// always were.
func tcpFlowSteps() []step   { return []step{{"tcp-flow", stepTCPFlow}} }
func sshConfigSteps() []step { return []step{{"ssh-config", stepSSHConfig}} }

// What a writer may get into a guest whose reader never reads before its
// writes stall: everything the path between the node and the destination
// holds. A writer that got past stallBound would be one the relay never pushed
// back on.
const (
	// relayCreditWindow is the runtime's bulk credit window per direction
	// (DEFAULT_BULK_WINDOW): bytes the guest admits before it withholds credit.
	relayCreditWindow = 8 << 20
	// socketPairSlack covers the kernel buffers of the Unix socket pair that
	// carries the bytes between the node and the runtime, and the runtime's
	// one record in flight (at most 256 KiB).
	socketPairSlack = 1 << 20
	// guestLoopbackSlack covers the guest kernel's loopback buffers between
	// the agent and the destination; 2.6 MiB was measured on the first run.
	guestLoopbackSlack = 4 << 20

	stallBound = relayCreditWindow + socketPairSlack + guestLoopbackSlack
	// fillIdle is how long one write may make no progress before fill treats
	// the destination as no longer taking bytes.
	fillIdle = 2 * time.Second
	// Exercise fresh control connections while the unread TCP stream reaches its credit limit.
	stalledReaderControlProbes = 8
	stalledReaderConnections   = 32
	controlProbeTimeout        = 5 * time.Second
)

// stepTCPFlow is the relay's guest TCP path held to its window against real
// stalled sockets in the guest: a destination that stops reading stalls the
// writer instead of the relay buffering without bound; a reader that stops
// reading does not wedge the guest; closing releases the guest's own socket;
// and a guest reset ends a blocked write with the guest's failure.
func stepTCPFlow(t *testing.T, s *smoke) {
	s.buildGuestFixture(t, "tcp-flow", "/tcp-flow")
	sb := s.sandbox(t)
	server, err := sb.ExecStream(s.ctx, "/tcp-flow", nil, microsandbox.WithExecStdinPipe(), microsandbox.WithExecTTY(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	var addresses map[string]string
	if err := json.Unmarshal([]byte(startupLine(t, s.ctx, server)), &addresses); err != nil {
		t.Fatal(err)
	}

	target, ok := s.m.GuestRelay(smokeTopic, 1)
	if !ok {
		t.Fatal("no relay target for the running topic")
	}
	t.Cleanup(func() { _ = target.Close() })
	dial := func(t *testing.T, mode string) net.Conn {
		t.Helper()
		conn, err := target.DialContext(s.ctx, "tcp", addresses[mode])
		if err != nil {
			t.Fatalf("dialing the guest's %s listener: %v", mode, err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	// responsive: an unrelated stream and a guest control both still work
	// while one stream is stalled.
	responsive := func(t *testing.T) {
		t.Helper()
		probe := dial(t, "echo")
		if err := probe.SetDeadline(time.Now().Add(controlProbeTimeout)); err != nil {
			t.Fatal(err)
		}
		want := []byte("unrelated stream")
		if _, err := probe.Write(want); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(want))
		if _, err := io.ReadFull(probe, got); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("an unrelated stream answered %q, %v", got, err)
		}
		if err := probe.Close(); err != nil {
			t.Fatal(err)
		}
		control, cancel := context.WithTimeout(s.ctx, controlProbeTimeout)
		defer cancel()
		if out, err := sb.Exec(control, "true", nil); err != nil || out.ExitCode() != 0 {
			// Preserve the failed control's evidence before test cleanup removes the guest.
			logContext, stopLogs := context.WithTimeout(s.ctx, controlProbeTimeout)
			const diagnosticLogTail = 200
			logs, logErr := sb.Logs(logContext, microsandbox.LogOptions{Tail: diagnosticLogTail, Sources: []microsandbox.LogSource{microsandbox.LogSourceSystem, microsandbox.LogSourceStderr}})
			stopLogs()
			if logErr != nil {
				t.Logf("read runtime diagnostics: %v", logErr)
			}
			for _, entry := range logs {
				t.Logf("runtime %s: %s", entry.Timestamp.Format(time.RFC3339Nano), entry.Text())
			}
			// Host logs have their own budget: a blocked guest must not prevent their capture.
			diagnostic, stopDiagnostic := context.WithTimeout(s.ctx, controlProbeTimeout)
			defer stopDiagnostic()
			children, childErr := sb.FS().ReadString(diagnostic, "/proc/1/task/1/children")
			t.Logf("guest child PIDs: %q; read error: %v", children, childErr)
			for _, pid := range strings.Fields(children) {
				status, statusErr := sb.FS().ReadString(diagnostic, "/proc/"+pid+"/status")
				t.Logf("guest process %s: %s; read error: %v", pid, status, statusErr)
			}
			if out != nil {
				t.Logf("guest control exit=%d stdout=%q stderr=%q", out.ExitCode(), out.Stdout(), out.Stderr())
			}
			t.Fatalf("stalled traffic blocked a guest control: %v", err)
		}
	}
	// fill writes until the destination stops taking bytes, and answers how
	// many it took. The deadline restarts before every write, so it measures
	// fillIdle without progress: an overall budget could expire while the relay
	// still drains, and a later write would then complete instead of blocking.
	fill := func(t *testing.T, conn net.Conn) int {
		t.Helper()
		block := make([]byte, 16<<10)
		written := 0
		for {
			if err := conn.SetWriteDeadline(time.Now().Add(fillIdle)); err != nil {
				t.Fatal(err)
			}
			n, err := conn.Write(block)
			written += n
			if err != nil {
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("writing into a stalled destination: %v", err)
				}
				break
			}
			if written > stallBound {
				t.Fatalf("%d bytes went into a destination that reads nothing", written)
			}
		}
		if err := conn.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		return written
	}

	t.Run("stalled destination", func(t *testing.T) {
		conn := dial(t, "input")
		written := fill(t, conn)
		responsive(t)

		// The agent-side socket in the guest's own table, before and after the
		// close a blocked writer is waiting on.
		_, port, err := net.SplitHostPort(addresses["input"])
		if err != nil {
			t.Fatal(err)
		}
		remote := fmt.Sprintf("0100007F:%04X", mustAtoi(t, port))
		local := ""
		for _, row := range guestSockets(t, s) {
			if row[2] == remote && row[9] != "0" {
				local = row[1]
			}
		}
		if local == "" {
			t.Fatal("the guest kernel shows no live agent-side socket to the destination")
		}
		pending := make(chan error, 1)
		go func() { _, err := conn.Write(make([]byte, 16<<10)); pending <- err }()
		// Bytes the destination never read cannot be delivered, so the close
		// fails — after the guest confirmed it released the socket.
		var unknown *vm.RemoteCleanupUnknown
		if err := conn.Close(); err == nil || errors.As(err, &unknown) {
			t.Fatalf("closing a stalled destination answered %v, want a confirmed failure to deliver", err)
		}
		if err := <-pending; err == nil {
			t.Fatal("closing did not end the blocked writer")
		}
		// An orphaned TIME_WAIT row may stay with inode zero; a nonzero inode
		// is a socket something still owns.
		for _, row := range guestSockets(t, s) {
			if row[1] == local && row[2] == remote && row[9] != "0" {
				t.Fatalf("the acknowledged close left the guest's socket: %v", row)
			}
		}
		t.Logf("stalled after %d bytes", written)
	})

	t.Run("stalled reader", func(t *testing.T) {
		for connection := range stalledReaderConnections {
			if !t.Run(strconv.Itoa(connection), func(t *testing.T) {
				conn := dial(t, "output")
				// The stream is flowing before the reader stops reading.
				first := make([]byte, 1)
				if _, err := io.ReadFull(conn, first); err != nil || first[0] != 0 {
					t.Fatalf("the first byte of the stream: %v, %v", first, err)
				}
				for range stalledReaderControlProbes {
					responsive(t)
				}
				// Across frame and buffer boundaries, in two partial reads.
				got := make([]byte, 16<<10)
				if _, err := io.ReadFull(conn, got[:1]); err != nil {
					t.Fatal(err)
				}
				if _, err := io.ReadFull(conn, got[1:]); err != nil {
					t.Fatal(err)
				}
				for i, b := range got {
					if b != byte(i+1) {
						t.Fatalf("byte %d of the stream = %d", i+1, b)
					}
				}
				if err := conn.Close(); err != nil {
					t.Fatalf("a full receive window hid the terminal acknowledgment: %v", err)
				}
			}) {
				t.FailNow()
			}
		}
	})

	t.Run("stalled HTTP receiver", func(t *testing.T) {
		conn := dial(t, "http")
		transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil }}
		defer transport.CloseIdleConnections()
		request, err := http.NewRequestWithContext(s.ctx, http.MethodGet, "http://"+addresses["http"], nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := (&http.Client{Transport: transport}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("streaming HTTP status %d", response.StatusCode)
		}
		responsive(t)
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	})

	// Last: the fixture takes exactly one reset, and exits once its stdin
	// closes.
	t.Run("guest reset ends a blocked writer", func(t *testing.T) {
		conn := dial(t, "input")
		fill(t, conn)
		pending := make(chan error, 1)
		go func() { _, err := conn.Write(make([]byte, 16<<10)); pending <- err }()
		stdin := server.TakeStdin()
		if stdin == nil {
			t.Fatal("the guest fixture has no control stdin")
		}
		if _, err := stdin.WriteCtx(s.ctx, []byte("reset\n")); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-pending:
			// net.ErrClosed is the relay or VM going away, not the guest's reset.
			if err == nil || errors.Is(err, net.ErrClosed) {
				t.Fatalf("the guest's reset did not end the blocked write: %v", err)
			}
			t.Logf("the reset ended the blocked write: %v", err)
		case <-s.ctx.Done():
			t.Fatal("the guest's reset never reached the blocked writer")
		}
		// The written bytes died with the reset, so the close reports them, and
		// the guest still confirms the socket's release.
		var unknown *vm.RemoteCleanupUnknown
		if err := conn.Close(); err == nil || errors.As(err, &unknown) {
			t.Fatalf("closing after a reset answered %v, want a confirmed failure to deliver", err)
		}
		if err := stdin.Close(); err != nil {
			t.Fatal(err)
		}
		awaitFixtureExit(t, s.ctx, server)
	})
}

// guestSockets is the guest init's TCP table, a row of fields per socket.
func guestSockets(t *testing.T, s *smoke) [][]string {
	t.Helper()

	table, err := s.sandbox(t).FS().ReadString(s.ctx, "/proc/1/net/tcp")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	for _, line := range strings.Split(table, "\n") {
		if fields := strings.Fields(line); len(fields) >= 10 {
			rows = append(rows, fields)
		}
	}
	return rows
}

func mustAtoi(t *testing.T, value string) int {
	t.Helper()

	n, err := strconv.Atoi(value)
	if err != nil {
		t.Fatalf("%q is not a port: %v", value, err)
	}
	return n
}

// stepSSHConfig is managed SSH on the topic: the node's public key snapshot
// provisioned into the guest, the agent bridge serving the host's keys, and
// the guest's own OpenSSH and git using them — `ssh -G` resolving the managed
// identity and agent, and a commit signed through the bridge and verified. A
// bridge that is gone fails the next signed commit and leaves HEAD alone.
//
// The image's user here is root. That a non-root image user's own global Git
// configuration survives provisioning is the production SSH proof's, over the
// shipped default image (`make sandbox-ssh-production`).
func stepSSHConfig(t *testing.T, s *smoke) {
	ring, keys := sshKeys(t)
	source := &protocol.RepositorySource{SSHCloneURL: "git@github.com:acme/smoke.git", HTTPSCloneURL: "https://github.com/acme/smoke.git"}
	endpoint, _, err := protocol.SSHRepositoryURL(source.SSHCloneURL)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := sshkeys.Snapshot{
		Project: &protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/smoke"},
		Source:  source, RepositoryEndpoint: &endpoint,
		Revision: 1, KnownHosts: sshkeys.BundledKnownHosts(), Keys: []sshkeys.Key{},
		Settings: sshkeys.Settings{
			AuthenticationKeyID: "key0", SigningKeyID: "key1",
			CommitterName: "Smoke Committer", CommitterEmail: "smoke@example.test",
		},
	}
	for i, key := range keys {
		snapshot.Keys = append(snapshot.Keys, sshkeys.Key{
			ID: fmt.Sprintf("key%d", i), Label: "Fixture", PublicKey: string(ssh.MarshalAuthorizedKey(key)),
			Algorithm: key.Type(), Fingerprint: ssh.FingerprintSHA256(key), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		})
	}
	user, err := s.m.ProvisionSSH(s.ctx, smokeTopic, 1, snapshot)
	if err != nil {
		t.Fatalf("provisioning SSH: %v", err)
	}
	bridge, err := s.m.StartSSHAgent(s.ctx, smokeTopic, 1, vm.SSHAgentConfig{
		User: user.UID, RuntimeDir: vm.SSHRuntimeDir,
		Apply:    func(context.Context, string) error { return nil },
		Validate: func(context.Context) error { return nil },
		Handle:   func(_ context.Context, p []byte) ([]byte, error) { return agentReply(ring, p) },
	})
	if err != nil {
		t.Fatalf("starting the agent bridge: %v", err)
	}
	t.Cleanup(func() { _ = bridge.Close() })

	shell := vm.NewShell(s.sandbox(t))
	check := func(script string) string {
		t.Helper()
		out, stderr, code, err := shell.Run(s.ctx, script, user.Home, nil)
		if err != nil || code != 0 {
			t.Fatalf("%q in the guest: %v exit=%d stdout=%q stderr=%q", script, err, code, out, stderr)
		}
		return strings.TrimSpace(out)
	}

	if got := check(`printf '%s\n%s' "$SSH_AUTH_SOCK" "$GIT_CONFIG_GLOBAL"`); got != vm.SSHSocket+"\n"+vm.SSHGlobalGitConfig(user) {
		t.Fatalf("the managed environment is %q", got)
	}
	config := strings.Split(check("ssh -G github.com"), "\n")
	for _, want := range []string{"identitiesonly yes", "identityfile " + vm.SSHConfigDir + "/key0.pub", "identityagent " + vm.SSHSocket} {
		if !slices.Contains(config, want) {
			t.Fatalf("ssh -G github.com lacks %q:\n%s", want, strings.Join(config, "\n"))
		}
	}
	identities := check("ssh-add -L")
	for _, key := range keys {
		if !strings.Contains(identities, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))) {
			t.Fatalf("the agent does not offer %s: %q", key.Type(), identities)
		}
	}

	// A commit signed through the bridge, verified by the guest's own git, and
	// attributed to the managed committer.
	check("mkdir -p signed && git -C signed init -q && git -C signed commit --allow-empty -m signed && git -C signed verify-commit HEAD")
	if got := check("git -C signed show -s --format='%cn <%ce>'"); got != snapshot.CommitterName+" <"+snapshot.CommitterEmail+">" {
		t.Fatalf("the signed commit is by %q", got)
	}

	// A bridge that is gone fails the next signed commit, and HEAD stays.
	before := check("git -C signed rev-parse HEAD")
	if err := bridge.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, code, err := shell.Run(s.ctx, "git -C signed commit --allow-empty -m must-fail", user.Home, nil); err != nil || code == 0 {
		t.Fatalf("a commit with no agent behind it was not refused: exit=%d %v", code, err)
	}
	if check("git -C signed rev-parse HEAD") != before {
		t.Fatal("a refused signing changed HEAD")
	}
}

// sshKeys is the host's keyring the bridge serves: an ed25519 and an RSA key.
func sshKeys(t *testing.T) (agent.Agent, []ssh.PublicKey) {
	t.Helper()

	ring := agent.NewKeyring()
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []any{ed, rsaKey} {
		if err := ring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := ring.List()
	if err != nil {
		t.Fatal(err)
	}
	var keys []ssh.PublicKey
	for _, key := range listed {
		parsed, err := ssh.ParsePublicKey(key.Blob)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, parsed)
	}
	return ring, keys
}

// agentReply answers one framed agent request from the keyring.
func agentReply(a agent.Agent, p []byte) ([]byte, error) {
	var input bytes.Buffer
	if err := sshagent.WriteFrame(&input, p); err != nil {
		return nil, err
	}
	wire := &agentWire{Reader: bytes.NewReader(input.Bytes())}
	if err := agent.ServeAgent(a, wire); !errors.Is(err, io.EOF) {
		return nil, err
	}
	return sshagent.ReadFrame(&wire.output)
}

// agentWire is one request in and its reply out, for agent.ServeAgent.
type agentWire struct {
	io.Reader
	output bytes.Buffer
}

func (w *agentWire) Write(p []byte) (int, error) { return w.output.Write(p) }
