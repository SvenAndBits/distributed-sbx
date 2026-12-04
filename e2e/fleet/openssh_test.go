//go:build fleetopenssh && (linux || darwin)

package fleetproof_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/fleetagent"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

const (
	topic                   = "fleet-topic-proof"
	topicGeneration  uint64 = 1
	prepareOperation        = "fleet-prepare"
)

// topicBoot is the applied guest boot Fleet signing is bound to.
var topicBoot = sshkeys.Binding{Generation: topicGeneration, OperationID: prepareOperation, Epoch: 1, BootID: "fleet-boot"}

type fixture struct {
	hub     *sshproof.Hub
	control *hublink.Control
	node    string
	machine store.FleetMachine
	server  sshdFixture
	config  string
	agents  string
	ctx     context.Context
	waiting chan struct{}
	clock   atomic.Pointer[time.Time]
	observe atomic.Bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{waiting: make(chan struct{}, 16)}
	now := time.Now().UTC()
	f.clock.Store(&now)
	ctx, cancel := context.WithTimeout(t.Context(), sshproof.Timeout)
	f.ctx = ctx
	t.Cleanup(cancel)
	version, err := exec.CommandContext(f.ctx, "ssh", "-V").CombinedOutput()
	if err != nil || !fleet.ClientSupported(string(version)) {
		t.Fatalf("Fleet proof requires OpenSSH 8.9+ from devbox: %v\n%s", err, version)
	}
	// The fixture controls only time. The hub still owns the real SQLite file,
	// encrypted private credential, enrollment and every authentication decision.
	// API.Now observes the real sign handler's deadline timer after its pending
	// request is registered. Install both clocks before any HTTP server starts.
	f.hub = sshproof.NewHubWithClock(t, func() time.Time { return *f.clock.Load() }, func() time.Time {
		if f.observe.Load() {
			f.waiting <- struct{}{}
		}
		return *f.clock.Load()
	})
	f.control, f.node = f.hub.ConnectControl(t, f.ctx)
	private, public := signingKey(t)
	f.server = startSSHD(t, f.ctx, public)
	body, err := json.Marshal(struct {
		Revision   uint64 `json:"revision"`
		Label      string `json:"label"`
		PrivateKey string `json:"privateKey"`
	}{0, "proof", string(private)})
	if err != nil {
		t.Fatal(err)
	}
	f.hub.Request(t, f.ctx, http.MethodPost, "/api/fleet/credentials", body, http.StatusOK)
	clear(private)
	clear(body)
	inv := f.inventory(t)
	inv, err = f.hub.Store.SaveFleetMachine(f.ctx, inv.Revision, "", store.FleetMachineSettings{Name: "loopback", Endpoint: "127.0.0.1", Port: f.server.port, Account: f.server.account, CredentialID: inv.Credentials[0].ID, HostKey: f.server.hostKey, NodeIDs: []string{f.node}})
	if err != nil {
		t.Fatal(err)
	}
	f.machine = inv.Machines[0]
	// An ad-hoc topic whose guest boot is acknowledged: Fleet signing is bound
	// to that boot, without a running VM.
	if _, err := f.hub.Store.CreateTopicLifecycle(f.ctx, store.Topic{ID: topic, NodeID: f.node, Name: "Fleet"}, prepareOperation, store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Store.AcknowledgeTopicSSH(f.ctx, f.node, topic, topicBoot); err != nil {
		t.Fatal(err)
	}
	f.share(t, store.FleetApproval)
	// Machine IDs plus Go's test-name directories exceed Unix socket path limits.
	// Own a short OS temporary directory instead; it contains only public sockets.
	agents, err := os.MkdirTemp("", "fleet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(agents); err != nil {
			t.Error(err)
		}
	})
	f.agents = agents
	listener, err := fleetagent.Listen(f.ctx, fleet.TargetAgentPath(agents, f.machine.ID), f.machine.ID, func(ctx context.Context, machine string) (fleetagent.Session, error) {
		socket, err := f.control.FleetOpen(ctx, topic, topicGeneration, topicBoot)
		if err != nil {
			return nil, err
		}
		return &fleetagent.Client{Authority: f.control, Socket: socket, Machine: machine, Validate: func(ctx context.Context) error { return ctx.Err() }}, nil
	}, func(err error) { t.Logf("Fleet relay closed a client: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	targets, err := f.control.FleetConfig(f.ctx, topic, topicGeneration)
	if err != nil || len(targets) != 1 {
		t.Fatalf("live Fleet config: %v (%d targets)", err, len(targets))
	}
	publicRoot := t.TempDir()
	if err := os.Chmod(publicRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := fleetagent.Publish(publicRoot, agents, targets)
	if err != nil {
		t.Fatal(err)
	}
	f.config = filepath.Join(directory, "ssh_config")
	for _, name := range []string{"ssh_config", "known_hosts", f.machine.ID + ".pub"} {
		contents, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(contents, []byte("PRIVATE KEY")) {
			t.Fatalf("private credential in %s", name)
		}
	}
	f.observe.Store(true)
	return f
}

func (f *fixture) inventory(t *testing.T) store.FleetSnapshot {
	t.Helper()
	inv, err := f.hub.Store.FleetInventory(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func (f *fixture) share(t *testing.T, policy store.FleetPolicy) {
	t.Helper()
	if _, err := f.hub.Store.SetTopicFleetShare(f.ctx, f.inventory(t).Revision, topic, f.machine.ID, policy); err != nil {
		t.Fatal(err)
	}
	f.hub.API.WakeFleetRequests()
}

type result struct {
	output      []byte
	diagnostics []byte
	err         error
}

func (f *fixture) start(t *testing.T, program string, input string, args ...string) <-chan result {
	t.Helper()
	return f.startWithConfig(t, f.config, program, input, args...)
}

func (f *fixture) startWithConfig(t *testing.T, config, program string, input string, args ...string) <-chan result {
	t.Helper()
	cmd := exec.CommandContext(f.ctx, program, append([]string{"-F", config}, args...)...)
	// No operator agent, identities, configuration or multiplex master is used.
	home := t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "SSH_AUTH_SOCK=" + filepath.Join(home, "absent-agent.sock")}
	cmd.Stdin = strings.NewReader(input)
	var output bytes.Buffer
	var diagnostics bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &diagnostics
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan result, 1)
	joined := make(chan struct{})
	go func() {
		err := cmd.Wait()
		done <- result{output: output.Bytes(), diagnostics: diagnostics.Bytes(), err: err}
		close(joined)
	}()
	t.Cleanup(func() {
		select {
		case <-joined:
		default:
			if err := cmd.Process.Kill(); err != nil && err != os.ErrProcessDone {
				t.Error(err)
			}
			<-joined
		}
	})
	return done
}

func (f *fixture) finish(t *testing.T, done <-chan result, success bool) string {
	t.Helper()
	return string(f.finishResult(t, done, success).output)
}

func (f *fixture) finishResult(t *testing.T, done <-chan result, success bool) result {
	t.Helper()
	select {
	case got := <-done:
		if len(got.diagnostics) != 0 {
			t.Logf("OpenSSH diagnostics: %s", got.diagnostics)
		}
		if (got.err == nil) != success {
			t.Fatalf("OpenSSH success=%v, want %v: %v\n%s\n%s\nsshd:\n%s", got.err == nil, success, got.err, got.output, got.diagnostics, f.server.logs.String())
		}
		if !success {
			var exit *exec.ExitError
			if !errors.As(got.err, &exit) || exit.ExitCode() != 255 {
				t.Fatalf("expected SSH authentication refusal (255), got %v", got.err)
			}
		}
		return got
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
		return result{}
	}
}

func (f *fixture) pending(t *testing.T) store.FleetRequest {
	t.Helper()
	select {
	case <-f.waiting:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	var response struct {
		Requests []store.FleetRequest `json:"requests"`
	}
	if err := json.Unmarshal(f.hub.Request(t, f.ctx, http.MethodGet, "/api/fleet/requests", nil, http.StatusOK), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Requests) != 1 {
		t.Fatalf("want one live OpenSSH attempt, got %d", len(response.Requests))
	}
	request := response.Requests[0]
	if request.TopicID != topic || request.NodeID != f.node || request.MachineID != f.machine.ID || request.Account != f.server.account {
		t.Fatal("approval request lost trusted topic/node/target context")
	}
	return request
}

func (f *fixture) decision(t *testing.T, request store.FleetRequest, decision string, status int) {
	t.Helper()
	f.hub.Request(t, f.ctx, http.MethodPost, "/api/fleet/requests/"+request.ID+"/decision", []byte(`{"decision":"`+decision+`"}`), status)
}

func (f *fixture) ssh(t *testing.T) <-chan result {
	return f.start(t, "ssh", "", fleet.Alias(f.machine.ID), "printf fleet-authenticated")
}

func TestFleetOpenSSHOnceAndTransfers(t *testing.T) {
	f := newFixture(t)
	done := f.ssh(t)
	f.decision(t, f.pending(t), "once", http.StatusNoContent)
	if output := f.finish(t, done, true); output != "fleet-authenticated" {
		t.Fatalf("remote command: %q", output)
	}
	source := filepath.Join(t.TempDir(), "source")
	remote := filepath.Join(t.TempDir(), "remote")
	download := filepath.Join(t.TempDir(), "download")
	writeFile(t, source, []byte("Fleet scp and sftp bytes\n"))
	// A fresh SCP authentication must request a new Once decision.
	done = f.start(t, "scp", "", source, fleet.Alias(f.machine.ID)+":"+remote)
	f.decision(t, f.pending(t), "once", http.StatusNoContent)
	f.finish(t, done, true)
	done = f.start(t, "sftp", "get "+remote+" "+download+"\n", "-b", "-", fleet.Alias(f.machine.ID))
	f.decision(t, f.pending(t), "once", http.StatusNoContent)
	f.finish(t, done, true)
	got, err := os.ReadFile(download)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("scp/sftp changed transferred bytes")
	}
	done = f.ssh(t)
	f.decision(t, f.pending(t), "deny", http.StatusNoContent)
	f.finish(t, done, false)
}

func TestFleetOpenSSHPermitsAndExpiry(t *testing.T) {
	for _, decision := range []string{"timed", "topic"} {
		t.Run(decision, func(t *testing.T) {
			f := newFixture(t)
			done := f.ssh(t)
			f.decision(t, f.pending(t), decision, http.StatusNoContent)
			f.finish(t, done, true)
			f.finish(t, f.ssh(t), true)
			if decision == "timed" {
				now := f.clock.Load().Add(15 * time.Minute)
				f.clock.Store(&now)
				done = f.ssh(t)
				request := f.pending(t)
				// The request has reached the real wait before the 90-second clock
				// advance. Wake rechecks the real store deadline without sleeping.
				// Published clock values are immutable while HTTP handlers read them.
				expired := now.Add(store.DefaultFleetApprovalLifetime)
				f.clock.Store(&expired)
				f.hub.API.WakeFleetRequests()
				f.finish(t, done, false)
				f.decision(t, request, "once", http.StatusConflict)
			} else {
				f.share(t, store.FleetDeny)
				f.finish(t, f.ssh(t), false)
			}
		})
	}
}

func TestFleetOpenSSHRejectsUnboundAndWrongPin(t *testing.T) {
	t.Run("ordinary-publickey", func(t *testing.T) {
		f := newFixture(t)
		f.share(t, store.FleetAllow)
		f.finish(t, f.ssh(t), true)
		// This forces the stock client's unbound userauth method. It does not
		// prove behavior against a server lacking host-bound advertisement:
		// OpenSSH 10.4 advertises it unconditionally, with no sshd_config switch.
		f.finish(t, f.start(t, "ssh", "", "-o", "PubkeyAuthentication=unbound", fleet.Alias(f.machine.ID), "printf forbidden"), false)
	})
	t.Run("wrong-pin", func(t *testing.T) {
		f := newFixture(t)
		f.share(t, store.FleetAllow)
		f.finish(t, f.ssh(t), true)
		private, host := signingKey(t)
		clear(private)
		settings := f.machine.FleetMachineSettings
		settings.HostKey = host
		if _, err := f.hub.Store.SaveFleetMachine(f.ctx, f.inventory(t).Revision, f.machine.ID, settings); err != nil {
			t.Fatal(err)
		}
		// The existing public config still trusts the actual sshd key: failure
		// must come from hubd's changed pin, not client known-host rejection.
		f.finish(t, f.ssh(t), false)
	})
	t.Run("wrong-account", func(t *testing.T) {
		f := newFixture(t)
		f.share(t, store.FleetAllow)
		f.finish(t, f.ssh(t), true)
		settings := f.machine.FleetMachineSettings
		settings.Account = f.server.account + "-wrong"
		if _, err := f.hub.Store.SaveFleetMachine(f.ctx, f.inventory(t).Revision, f.machine.ID, settings); err != nil {
			t.Fatal(err)
		}
		// The real target still accepts the original account/key. The hub must
		// reject its genuine userauth blob after the configured account changes.
		f.finish(t, f.ssh(t), false)
	})
}

func TestFleetOpenSSHInvalidation(t *testing.T) {
	for _, change := range []string{"archive", "remove", "hub-stop"} {
		t.Run(change, func(t *testing.T) {
			f := newFixture(t)
			done := f.ssh(t)
			request := f.pending(t)
			switch change {
			case "archive":
				archived := true
				if _, err := f.hub.Store.SetTopicView(f.ctx, f.node, topic, store.TopicViewPatch{Archived: &archived}); err != nil {
					t.Fatal(err)
				}
			case "remove":
				if _, err := f.hub.Store.DeleteFleetMachine(f.ctx, f.inventory(t).Revision, f.machine.ID); err != nil {
					t.Fatal(err)
				}
			case "hub-stop":
				f.hub.API.Stop()
			}
			f.hub.API.WakeFleetRequests()
			f.finish(t, done, false)
			f.decision(t, request, "once", http.StatusConflict)
			f.finish(t, f.ssh(t), false)
		})
	}
}

// This proves the enrolled control link's actual tunnel reconnect, not a node
// process restart or topic runtime reconstruction. The same link and public-only
// client configuration must acquire new connection-scoped signing authority.
func TestFleetOpenSSHControlReconnect(t *testing.T) {
	f := newFixture(t)
	done := f.ssh(t)
	request := f.pending(t)
	previous, connected := f.hub.Nodes.Get(f.node)
	if !connected {
		t.Fatal("pending authentication has no enrolled node connection")
	}
	// Reconciliation can read the API clock too. Observe only sign waits, not
	// reconnect bookkeeping; the connection event follows its completed drain.
	f.observe.Store(false)
	if !f.hub.Nodes.DisconnectConnection(previous) {
		t.Fatal("did not close the pending attempt's current reverse tunnel")
	}
	f.finish(t, done, false)
	select {
	case current := <-f.hub.Connections:
		if current.Record.ID != previous.Record.ID || current.InstanceID != previous.InstanceID || current.BaseURL == previous.BaseURL {
			t.Fatal("link did not reconnect the same enrolled node on a new tunnel")
		}
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	f.decision(t, request, "once", http.StatusConflict)
	targets, err := f.control.FleetConfig(f.ctx, topic, topicGeneration)
	if err != nil || len(targets) != 1 || targets[0].ID != f.machine.ID {
		t.Fatalf("new connection lost public Fleet configuration: %v", err)
	}
	f.observe.Store(true)
	done = f.ssh(t)
	fresh := f.pending(t)
	if fresh.ID == request.ID {
		t.Fatal("new authentication reused the disconnected approval request")
	}
	f.decision(t, fresh, "once", http.StatusNoContent)
	f.finish(t, done, true)
}
