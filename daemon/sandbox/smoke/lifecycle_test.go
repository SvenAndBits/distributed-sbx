//go:build sandboxvm

package smoke

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
	"go.yaml.in/yaml/v4"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// stepSoftReset is the allowlist loop: the operator narrows the network policy
// and the topic's work survives it. The disk comes through the reset — a
// marker and an installed dependency — the destination the new policy denies
// is refused on the way out rather than never resolved, the reset reports its
// phases, and the GitHub grant is still live: the reset registered the
// secrets again on the snapshot boot.
func stepSoftReset(t *testing.T, s *smoke) {
	reach := "wget -q -T 10 -O - " + s.host.endpoint + reachablePath
	s.must(t, "echo written > "+marker)
	s.must(t, `printf '#!/bin/sh\necho dep-ok\n' > /usr/local/bin/dep && chmod +x /usr/local/bin/dep`)
	if out, exit := s.probe(t, reach); exit != 0 || out != reachableBody {
		t.Fatalf("the allowed destination answered %q, exit %d", out, exit)
	}

	narrowed := *s.cfg
	narrowed.Network.Allow = nil
	logged := runtimeLogNow(t)
	var rec recorder
	if err := s.m.SoftReset(s.ctx, smokeTopic, 1, &narrowed, s.checkout, nil, s.secret, s.grant, nil, protocol.SandboxLogOff, rec.report); err != nil {
		t.Fatalf("soft-resetting %s: %v", smokeTopic, err)
	}
	s.cfg = &narrowed
	if got := rec.phases(); !slices.Equal(got, []string{vm.PhaseStopping, vm.PhaseSnapshotting, vm.PhaseBooting}) {
		t.Fatalf("soft reset phases = %v, want the stop, the snapshot and the boot", got)
	}
	s.requireState(t, vm.StateRunning)
	// The reset removed the sandbox and created it again under its name: the
	// new runtime writes on in the same log directory.
	requireLogLink(t)
	if !strings.HasPrefix(runtimeLogNow(t), logged) {
		t.Fatal("the runtime log lost what it held before the soft reset")
	}

	if out, exit := s.sh(t, "cat "+marker); exit != 0 || out != "written" {
		t.Fatalf("after a soft reset the marker reads %q, exit %d", out, exit)
	}
	if out, exit := s.sh(t, "dep"); exit != 0 || out != "dep-ok" {
		t.Fatalf("after a soft reset the installed dependency answered %q, exit %d", out, exit)
	}
	out, exit := s.probe(t, reach)
	if exit == 0 {
		t.Fatalf("a destination the new policy denies was still reachable: %q", out)
	}
	// busybox says "bad address" when it never resolved the name: a broken
	// fixture passing as a denial.
	if strings.Contains(out, "bad address") {
		t.Fatalf("the denied fetch never resolved its destination: %q", out)
	}
	requireGrantLive(t, s)
	if env := s.must(t, "env"); strings.Contains(env, cloneToken) {
		t.Error("the real token is in the guest's environment after the reset")
	}
	proveRelayTrust(t, s, true)
}

// stepReconcile is the node restarting: the manager that booted the topic
// lets go of it with the VM still running, and a new node over a new manager
// reconciles the machine — the topic comes back ready, the same VM with the
// same disk, and the inventory names both its sandbox and the snapshot the
// soft reset left, which is what a reap would take away together.
func stepReconcile(t *testing.T, s *smoke) {
	// A value only this run's guest holds: a terminal that prints it runs in
	// this VM, not a fresh one.
	guestMark := "reconcile-" + rand.Text()
	s.must(t, "umask 022; printf %s "+guestMark+" > "+reconcileMarker)
	original := newRestartNode(t, s, s.m)
	s.root.Cleanup(func() { _ = original.Close() })
	if err := original.ReconcileSandboxes(s.ctx); err != nil {
		t.Fatal(err)
	}
	openReconciledTerminal(t, s, original, guestMark)
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	detach, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	// Detaching stops the first manager's deny reader too: a reader that
	// ignored cancellation would hang here.
	if err := s.m.Detach(detach); err != nil {
		t.Fatalf("detaching the first manager: %v", err)
	}

	s.m = vm.NewManager()
	s.m.UseCgroup(s.tree)
	s.m.UseGuestImage(s.guestImage)
	s.m.UseLogRoot(sandboxtest.LogRoot(t))
	if _, err := s.m.Sandbox(smokeTopic, 1); err == nil {
		t.Fatal("a fresh manager claimed the VM before reconciling")
	}
	restarted := newRestartNode(t, s, s.m)
	s.root.Cleanup(func() { _ = restarted.Close() })
	if err := restarted.ReconcileSandboxes(s.ctx); err != nil {
		t.Fatalf("reconciling: %v", err)
	}
	s.restarted = restarted
	freshTerminal := openReconciledTerminal(t, s, restarted, guestMark)
	if err := restarted.CloseTerminal(freshTerminal.ID, true); err != nil {
		t.Fatal(err)
	}

	if prep, found := restarted.TopicPreparation(smokeTopic); !found || prep.Status != "ready" {
		t.Fatalf("the reconciled topic reads %+v, %v; want it ready", prep, found)
	}
	s.requireState(t, vm.StateRunning)
	if out, exit := s.sh(t, "cat "+marker); exit != 0 || out != "written" {
		t.Fatalf("after reconciling the marker reads %q, exit %d", out, exit)
	}

	owned, err := s.m.Inventory(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var entry vm.TopicResources
	for _, e := range owned {
		if e.Topic == smokeTopic {
			entry = e
		}
	}
	if entry.Sandbox != protocol.SandboxResourceIdentity(smokeTopic, 1) || entry.Snapshot != protocol.SandboxResourceIdentity(smokeTopic, 1) {
		t.Fatalf("the inventory reads %+v for %s; want its sandbox and its snapshot", entry, smokeTopic)
	}
	// The snapshot group carries the sandbox's name, so the one identity a
	// reap names covers both.
	if got := entry.Identities(); len(got) != 1 || got[0] != entry.Sandbox {
		t.Fatalf("%s occupies %v; want its one shared name", smokeTopic, got)
	}
}

const restartBootOperation = "op_smoke_restart_boot"

func newRestartNode(t *testing.T, s *smoke, manager *vm.Manager) *node.Node {
	t.Helper()
	n, err := node.New(node.Config{ID: "nod_smoke_restarted", Cols: 80, Rows: 24, Logger: slog.Default(), Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(restartSandbox{nodeSandbox: nodeSandbox{m: manager}, smoke: s}, nil, nil, nil)
	// As in stepRelayRearm, the real manager completed this fixture's boot
	// directly; reconnect must also retain that successful operation's custody.
	custody := &node.AcceptanceStore{Dir: s.root.TempDir()}
	if err := custody.Accept(smokeTopic, node.Acceptance{OperationID: restartBootOperation, Kind: "prepare", Generation: 1, Daemon: "original-node"}); err != nil {
		t.Fatal(err)
	}
	if err := custody.Complete(smokeTopic, node.LastApplied{OperationID: restartBootOperation, Generation: 1, Outcome: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	n.UseLifecycleCustody(custody, nil)
	return n
}

// Only execution is supplied here; lifecycle and VM state use the production
// manager.
type restartSandbox struct {
	nodeSandbox
	smoke *smoke
}

func (m restartSandbox) GuestArgv(topic string, generation uint64, argv []string, _ string, endpoint string, env map[string]string) ([]string, bool) {
	name, err := vm.SandboxName(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.WrapperArgv(m.smoke.nodeBinary, name, "/", endpoint, m.smoke.runtime, env, argv), true
}

// reconcileMarker is a guest file every user can read; stepReconcile writes it
// into the running VM before the first node reconciles.
const reconcileMarker = "/tmp/smoke-reconcile-marker"

// openReconciledTerminal opens a terminal on the reconciled topic through the
// production wrapper and guest, after restoring the hub-owned launch metadata
// through the same inventory path a reconnect uses, and waits for the
// terminal's shell to print guestMark from reconcileMarker.
func openReconciledTerminal(t *testing.T, s *smoke, n *node.Node, guestMark string) protocol.TerminalCreationResult {
	t.Helper()
	canonical, err := yaml.Marshal(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := sandbox.RuntimeConfigHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	stamp := &protocol.EffectiveSandboxConfig{YAML: canonical, RuntimeConfigHash: hash}
	inventory := n.LifecycleInventory(s.ctx, protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{
		TopicID: smokeTopic, Generation: 1, Dir: s.checkout, EffectiveSandboxConfig: stamp, ExpectedBootOperationID: restartBootOperation,
	}}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceReady {
		t.Fatalf("sandbox reconnect did not establish ready launch metadata: %+v", inventory)
	}
	term, err := n.OpenTerminal(protocol.TerminalOpenCommand{
		TopicID: smokeTopic,
		Shells:  protocol.ShellList{Entries: []protocol.ShellEntry{{Kind: protocol.ShellSh, Enabled: true}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	live, err := n.LiveTerminal(term.ID)
	if err != nil {
		t.Fatalf("the terminal did not start: %v", err)
	}
	// The typed command echoes "__reconciled__%s"; only the guest's output
	// joins the prefix to the marker's contents.
	awaitTerminalOutput(t, s.ctx, live, `printf '__reconciled__%s\n' "$(cat `+reconcileMarker+`)"`, "__reconciled__"+guestMark)
	return term
}

// statsListenPort is what the listener in the guest binds: a fixed port, so
// the reading can be searched for it.
const statsListenPort = 9099

// spinnerMark is in the spinning shell's command line, so the reading can find
// it.
const spinnerMark = "DISTRIBUTED_STATS_SPINNER"

// stepNodeStats is the node's stats for the sandboxed topic: `distributed-node
// stats` on the guest's copy of the binary, over the VM's own process table
// and parsed back on the host. The machine is the VM — its processors and
// memory — a listener started in the guest is in it with its socket, a
// spinning process is in it and burns a processor, and this host's own
// listener is not there.
func stepNodeStats(t *testing.T, s *smoke) {
	s.buildGuestFixture(t, "relay-server", "/relay-server")
	sb := s.sandbox(t)
	// Each prints its line once it runs, the listener with its port bound:
	// the guest says when it is ready, nothing waits on a guess.
	listenArg := fmt.Sprintf(":%d", statsListenPort)
	listening, err := sb.ExecStream(s.ctx, "/relay-server", []string{listenArg}, microsandbox.WithExecStdinPipe(), microsandbox.WithExecCwd("/"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listening.Close() })
	startupLine(t, s.ctx, listening)
	// The line comes after the fork, and closing stdin ends the child and then
	// the parent.
	spinner, err := sb.ExecStream(s.ctx, "/bin/sh", []string{"-c", "sh -c '" + spinnerMark + "=1; while :; do :; done' & echo spinning; read -r _; kill $!"},
		microsandbox.WithExecStdinPipe(), microsandbox.WithExecCwd("/"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spinner.Close() })
	startupLine(t, s.ctx, spinner)

	host, err := (&net.ListenConfig{}).Listen(s.ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	hostPort := host.Addr().(*net.TCPAddr).Port
	hostSnapshot, err := stats.Sample(s.ctx)
	if err != nil {
		t.Fatal(err)
	}

	source, err := s.restarted.TopicStats(smokeTopic, "")
	if err != nil {
		t.Fatalf("the node's stats source for the sandboxed topic: %v", err)
	}
	before, err := source.Sample(s.ctx)
	if err != nil {
		t.Fatalf("the first guest reading: %v", err)
	}
	// The dashboard's own interval: a rate only exists between two readings.
	time.Sleep(2 * time.Second)
	reading, err := source.Sample(s.ctx)
	if err != nil {
		t.Fatalf("the second guest reading: %v", err)
	}

	if reading.CPUs != smokeCPUs {
		t.Errorf("the reading has %d processors, want the VM's %d (this host has %d)", reading.CPUs, smokeCPUs, hostSnapshot.CPUs)
	}
	if reading.Memory <= 0 || reading.Memory >= hostSnapshot.Memory {
		t.Errorf("the reading has %d bytes of memory; this host has %d, the VM %d MiB", reading.Memory, hostSnapshot.Memory, smokeMemory)
	}
	var listener stats.Process
	initSeen := false
	spinners := map[int]bool{}
	for _, one := range reading.Processes {
		switch {
		case one.PID == 1:
			initSeen = true
		case one.Command == "/relay-server "+listenArg:
			listener = one
		case strings.Contains(one.Command, spinnerMark):
			spinners[one.PID] = true
		}
	}
	if !initSeen {
		t.Error("the reading has no pid 1; it is not a whole machine's table")
	}
	if listener.PID == 0 || listener.Resident <= 0 {
		t.Fatalf("the listener in the reading is %+v", listener)
	}
	if len(spinners) == 0 {
		t.Fatal("the reading has no spinning process")
	}
	busy := false
	for _, rate := range stats.Rates(before, reading) {
		busy = busy || spinners[rate.PID] && rate.Percent > 0
	}
	if !busy {
		t.Error("no spinning process burnt any processor between the two readings")
	}
	found := false
	for _, port := range reading.Ports {
		if port.Port == hostPort {
			t.Errorf("the reading carries this host's own listening port: %+v", port)
		}
		if port.Port == statsListenPort {
			found = true
			// Go binds the v6 wildcard with v4 mapped onto it.
			if port.PID != listener.PID || port.Protocol != "tcp6" || port.Address != "::" || port.Cwd != "/" {
				t.Errorf("the listener's port row is %+v, listener pid %d", port, listener.PID)
			}
		}
	}
	if !found {
		t.Fatalf("the reading does not carry port %d: %+v", statsListenPort, reading.Ports)
	}
	endFixture(t, s.ctx, spinner)
	endFixture(t, s.ctx, listening)
}

// relayReady is what the relay server announces once it listens.
type relayReady struct{ HTTP, HTTPS, Boot string }

// stepNodeRelay resolves request targets through the reconciled node onto a server in
// the guest: HTTP and HTTPS carry a megabyte both ways and a websocket, a
// guest reset is the guest's failure and a guest half-close its EOF, a
// cancelled request aborts its sockets. Each resolved destination belongs to one
// VM run, but the same target reaches a restarted VM. Another generation or topic has none, and
// a listener on the host is not one of the guest's.
func stepNodeRelay(t *testing.T, s *smoke) {
	s.buildGuestFixture(t, "relay-server", "/relay-server")
	server, err := s.sandbox(t).ExecStream(s.ctx, "/relay-server", nil, microsandbox.WithExecStdinPipe(), microsandbox.WithExecUser("65534:65534"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	var ready relayReady
	if err := json.Unmarshal([]byte(startupLine(t, s.ctx, server)), &ready); err != nil {
		t.Fatal(err)
	}

	open := func(t *testing.T, ctx context.Context, target string) *node.RelayDestination {
		t.Helper()
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil {
			t.Fatal(err)
		}
		req := protocol.RelayTarget{TopicID: smokeTopic, Port: port, PublicHost: "relay.example"}
		probe, err := s.restarted.ProbeRelay(ctx, req)
		if err != nil {
			t.Fatalf("probing relay target %s: %v", target, err)
		}
		if probe.Scheme != u.Scheme {
			t.Fatalf("the probe detected %s, want %s", probe.Scheme, u.Scheme)
		}
		req.Scheme = probe.Scheme
		destination, err := s.restarted.Resolve(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return destination
	}

	for _, target := range []string{ready.HTTP, ready.HTTPS} {
		t.Run(target[:strings.Index(target, ":")], func(t *testing.T) {
			ctx, cancel := context.WithCancel(s.ctx)
			defer cancel()
			lease := open(t, ctx, target)
			// The guest's TLS is trusted, as the relay transport trusts it.
			transport := &http.Transport{DialContext: lease.DialContext, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport}

			if strings.HasPrefix(target, "http:") {
				// A guest RST is the guest's failure, not an EOF.
				reset, err := lease.DialContext(s.ctx, "tcp", "ignored")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(reset, "GET /reset HTTP/1.1\r\nHost: guest\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				if _, err := io.ReadAll(reset); err == nil {
					t.Fatal("a guest reset read as an end of stream")
				}
				if n, err := reset.Write([]byte("after failure")); n != 0 || err == nil {
					t.Fatalf("a write after the guest's failure: n=%d err=%v", n, err)
				}
				_ = reset.Close()

				// A guest half-close is an EOF this side reads while it can
				// still write, and what it writes arrives.
				half, err := lease.DialContext(s.ctx, "tcp", "ignored")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(half, "GET /half-close HTTP/1.1\r\nHost: guest\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				if n, err := half.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
					t.Fatalf("the guest's half-close read as n=%d err=%v", n, err)
				}
				if _, err := io.WriteString(half, "after EOF"); err != nil {
					t.Fatal(err)
				}
				if err := half.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
					t.Fatal(err)
				}
				if said := startupLine(t, s.ctx, server); said != "half-close:after EOF\n" {
					t.Fatalf("the guest received %q after its EOF", said)
				}
				_ = half.Close()
			}

			body := make([]byte, 1<<20)
			for i := range body {
				body[i] = byte(i)
			}
			request, err := http.NewRequestWithContext(s.ctx, http.MethodPost, target+"/echo", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || !bytes.Equal(got, body) || response.Header.Get("X-Guest-Boot") != ready.Boot {
				t.Fatalf("the guest's echo came back %d bytes, %v, boot %q", len(got), err, response.Header.Get("X-Guest-Boot"))
			}

			ws, _, err := websocket.Dial(s.ctx, strings.Replace(target, "http", "ws", 1)+"/ws", &websocket.DialOptions{HTTPClient: client})
			if err != nil {
				t.Fatal(err)
			}
			if err := ws.Write(s.ctx, websocket.MessageBinary, body[:1024]); err != nil {
				t.Fatal(err)
			}
			kind, received, err := ws.Read(s.ctx)
			if err != nil || kind != websocket.MessageBinary || !bytes.Equal(received, body[:1024]) {
				t.Fatalf("the websocket echo: %v", err)
			}
			_ = ws.CloseNow()

			waiting, stopWaiting := context.WithCancel(s.ctx)
			request, err = http.NewRequestWithContext(waiting, http.MethodGet, target+"/wait", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err = client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			stopWaiting()
			if _, err := response.Body.Read(make([]byte, 1)); err == nil {
				t.Fatal("a cancelled response kept reading")
			}
			_ = response.Body.Close()
		})
		if t.Failed() {
			t.FailNow()
		}
	}

	// Cancelling a request aborts a socket blocked on it: the read fails rather
	// than reporting orderly EOF, whether the SDK or local socket ends it first.
	requestCtx, cancelRequest := context.WithCancel(s.ctx)
	defer cancelRequest()
	conn, err := open(t, requestCtx, ready.HTTP).DialContext(requestCtx, "tcp", "ignored")
	if err != nil {
		t.Fatal(err)
	}
	closedRead := make(chan error, 1)
	go func() { _, err := conn.Read(make([]byte, 1)); closedRead <- err }()
	cancelRequest()
	select {
	case err := <-closedRead:
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("a cancelled request's read ended with %v", err)
		}
	case <-s.ctx.Done():
		t.Fatal("a cancelled request kept its socket")
	}

	if _, ok := s.m.GuestRelay(smokeTopic, 2); ok {
		t.Fatal("another generation reached the topic's VM")
	}
	if _, ok := s.m.GuestRelay("tpc_foreign", 1); ok {
		t.Fatal("another topic reached the topic's VM")
	}
	foreign, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreign.Close() })
	if _, err := s.restarted.Resolve(s.ctx, protocol.RelayTarget{
		TopicID: smokeTopic, Port: foreign.Addr().(*net.TCPAddr).Port, Scheme: "http", PublicHost: "relay.example",
	}); err == nil {
		t.Fatal("the guest relay authorized a listener on the host")
	}

	endFixture(t, s.ctx, server)
	// Keep exactly the same serialized target across a disk-preserving restart.
	previous, err := url.Parse(ready.HTTP)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(previous.Port())
	if err != nil {
		t.Fatal(err)
	}
	target := protocol.RelayTarget{TopicID: smokeTopic, Port: port, Scheme: "http", PublicHost: "relay.example"}
	header, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer((&httpapi.Server{Node: s.restarted, Token: "smoke-relay"}).Handler())
	defer api.Close()
	checkBoot := func(want string) {
		t.Helper()
		req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, api.URL+"/relay/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer smoke-relay")
		req.Header.Set(protocol.RelayTargetHeader, string(header))
		response, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || response.Header.Get("X-Guest-Boot") != want {
			t.Fatalf("same target after restart: status %d, boot %q, want %s", response.StatusCode, response.Header.Get("X-Guest-Boot"), want)
		}
	}
	// Start on the known port before the restart to establish the precondition.
	before, err := s.sandbox(t).ExecStream(s.ctx, "/relay-server", []string{previous.Host}, microsandbox.WithExecStdinPipe(), microsandbox.WithExecUser("65534:65534"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = before.Close() })
	if err := json.Unmarshal([]byte(startupLine(t, s.ctx, before)), &ready); err != nil {
		t.Fatal(err)
	}
	checkBoot(ready.Boot)
	endFixture(t, s.ctx, before)
	if err := s.m.SoftReset(s.ctx, smokeTopic, 1, s.cfg, s.checkout, nil, s.secret, s.grant, nil, protocol.SandboxLogOff, nil); err != nil {
		t.Fatalf("restarting VM with unchanged relay target: %v", err)
	}
	after, err := s.sandbox(t).ExecStream(s.ctx, "/relay-server", []string{previous.Host}, microsandbox.WithExecStdinPipe(), microsandbox.WithExecUser("65534:65534"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = after.Close() })
	var restarted relayReady
	if err := json.Unmarshal([]byte(startupLine(t, s.ctx, after)), &restarted); err != nil {
		t.Fatal(err)
	}
	if restarted.HTTP != ready.HTTP || restarted.Boot == ready.Boot {
		t.Fatalf("restart did not replace boot on same address: before %+v, after %+v", ready, restarted)
	}
	checkBoot(restarted.Boot)
	s.oldDestination = open(t, s.ctx, restarted.HTTP)
	s.oldRun = restarted
	endFixture(t, s.ctx, after)
}

// stepDelete is the hard reset as the node composes it: Delete, then a fresh
// create. The disk is really gone — the marker with it — the VM and its
// snapshot are off the inventory in between, and a config that exposes nothing
// gets no /mnt/host. A resolved request onto the old run is fenced from the new one even
// with a listener on the port it named, while a new request onto
// that listener reaches it.
func stepDelete(t *testing.T, s *smoke) {
	logged := runtimeLogNow(t)
	if err := s.m.Delete(s.ctx, smokeTopic, 1); err != nil {
		t.Fatalf("deleting %s: %v", smokeTopic, err)
	}
	s.requireState(t, vm.StateAbsent)
	requireLogsOutlive(t, logged)
	if _, err := s.m.Sandbox(smokeTopic, 1); err == nil {
		t.Fatal("a deleted topic still has an attached VM")
	}
	owned, err := s.m.Inventory(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range owned {
		if entry.Topic == smokeTopic {
			t.Fatalf("the deleted topic is still on the machine: %+v", entry)
		}
	}

	bare := &sandbox.Config{ResolvedImage: smokeImage, CPUs: s.cfg.CPUs, Memory: s.cfg.Memory}
	if err := s.m.Create(s.ctx, smokeTopic, 1, bare, s.checkout, nil, nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
		t.Fatalf("re-creating %s after the delete: %v", smokeTopic, err)
	}
	s.requireState(t, vm.StateRunning)
	requireLogLink(t)
	if out, exit := s.sh(t, "echo hello from the topic"); exit != 0 || out != "hello from the topic" {
		t.Fatalf("exec in the new VM = %q, exit %d", out, exit)
	}
	// This fresh boot registered no secrets. Prove the disk precondition and
	// the wrapper's unset environment, even if a caller supplied a stale path.
	s.must(t, "test ! -e "+vm.GuestInterceptionCA)
	withoutCA := s.wrapEnv(t, "", fixtureRows, fixtureCols, map[string]string{vm.CAGuestEnvVar: vm.GuestInterceptionCA}, "sh", "-c", `test -z "${DISTRIBUTED_CA+x}"`)
	withoutCA.requireExit(t, 0)
	proveRelayTrust(t, s, false)
	if _, exit := s.sh(t, "cat "+marker); exit == 0 {
		t.Fatal("the marker survived a hard reset")
	}
	if _, exit := s.sh(t, "test -e "+vm.HostMount); exit == 0 {
		t.Errorf("%s is there for a config that exposed nothing", vm.HostMount)
	}

	// Without a listener where the old lease points, its dial fails fenced or
	// not: the new run listens on the very address.
	previous, err := url.Parse(s.oldRun.HTTP)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(previous.Port())
	if err != nil {
		t.Fatal(err)
	}
	s.buildGuestFixture(t, "relay-server", "/relay-server")
	server, err := s.sandbox(t).ExecStream(s.ctx, "/relay-server", []string{previous.Host}, microsandbox.WithExecStdinPipe(), microsandbox.WithExecUser("65534:65534"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	var ready relayReady
	if err := json.Unmarshal([]byte(startupLine(t, s.ctx, server)), &ready); err != nil {
		t.Fatal(err)
	}
	if ready.HTTP != s.oldRun.HTTP || ready.Boot == s.oldRun.Boot {
		t.Fatalf("the new run listens at %s in boot %s; want the old run's %s in a boot other than %s", ready.HTTP, ready.Boot, s.oldRun.HTTP, s.oldRun.Boot)
	}

	// A destination resolved before deletion cannot reach the replacement VM.
	_, err = s.oldDestination.DialContext(s.ctx, "tcp", "ignored")
	if err == nil {
		t.Fatal("a request resolved onto the old run reached the new one")
	}
	if !errors.Is(err, node.ErrSandboxNotReady) {
		t.Fatalf("a request resolved onto the old run was refused with %v; want sandbox unavailable", err)
	}

	requestCtx, cancelRequest := context.WithCancel(s.ctx)
	defer cancelRequest()
	fresh, err := s.restarted.Resolve(requestCtx, protocol.RelayTarget{TopicID: smokeTopic, Port: port, Scheme: "http", PublicHost: "relay.example"})
	if err != nil {
		t.Fatalf("resolving a request onto the new run: %v", err)
	}
	transport := &http.Transport{DialContext: fresh.DialContext}
	request, err := http.NewRequestWithContext(s.ctx, http.MethodGet, ready.HTTP, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("a lease onto the new run: %v", err)
	}
	_ = response.Body.Close()
	transport.CloseIdleConnections()
	if got := response.Header.Get("X-Guest-Boot"); response.StatusCode != http.StatusOK || got != ready.Boot {
		t.Fatalf("a lease onto the new run answered %d from boot %q, want boot %s", response.StatusCode, got, ready.Boot)
	}
	endFixture(t, s.ctx, server)
}

// stepResetSweep is `distributed-node reset` — the production verb, in the
// sandbox-capable binary, building its own reaper out of this machine's
// runtime — sweeping the topic off the machine: the credential goes, the
// sandbox is named as it goes, and nothing of it is left in the runtime's
// home.
func stepResetSweep(t *testing.T, s *smoke) {
	detach, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	if err := s.m.Detach(detach); err != nil {
		t.Fatalf("letting go of the topic before the sweep: %v", err)
	}

	root, err := setup.DataRootFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	home := root.Runtime()
	identity := protocol.SandboxResourceIdentity(smokeTopic, 1)
	// The precondition the swept disk is judged by: the runtime really keeps
	// state named after the topic, so an empty walk after the sweep cannot be
	// a place the runtime never wrote.
	if held := runtimeStateFor(t, home, identity); len(held) == 0 {
		t.Fatalf("the runtime under %s holds nothing named %s", home, identity)
	}
	logged := runtimeLogNow(t)

	credentials := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(credentials, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Named outright: reset otherwise reads the data root of whichever node
	// unit this machine runs, which is not the suite's.
	reset := exec.CommandContext(s.ctx, s.nodeBinary, "reset", "--credentials", credentials, "--data-dir", string(root))
	reset.Env = append(os.Environ(), setup.RuntimeDirEnv+"="+s.runtime.Dir)
	out, err := reset.CombinedOutput()
	if err != nil {
		t.Fatalf("distributed-node reset: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), identity) {
		t.Errorf("reset printed %q, want it to name %s", out, identity)
	}
	if _, err := os.Stat(credentials); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s survived the reset: %v", credentials, err)
	}
	owned, err := vm.NewManager().Inventory(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range owned {
		if entry.Topic == smokeTopic {
			t.Errorf("%+v is still on this machine after a reset", entry)
		}
	}
	// Volumes included: a topic's disk has no name of its own and lives under
	// its sandbox, so what has to be gone is the runtime's own state for it.
	if left := runtimeStateFor(t, home, identity); len(left) != 0 {
		t.Errorf("the runtime still holds %v after a reset", left)
	}
	// The logs are the node's, beside the runtime home: the reset leaves them
	// for the node's sweeper to delete by age.
	requireLogsOutlive(t, logged)
}

// emptiedSnapshotGroup reports a snapshot group the runtime has emptied, which
// is not state: the runtime keeps a group's directory, with its head record
// and lock, after its last member is removed, and offers no call that removes
// it. It holds no disk, and the inventory lists it as nothing.
func emptiedSnapshotGroup(path string) bool {
	data, err := os.ReadFile(filepath.Join(path, "group.json"))
	if err != nil {
		return false
	}
	var group struct {
		Schema string          `json:"schema"`
		Head   json.RawMessage `json:"head"`
	}
	// Only a valid, explicitly empty head record proves there is no retained
	// snapshot. Missing, corrupt or dangling heads are leftover runtime state.
	if err := json.Unmarshal(data, &group); err != nil || group.Schema != "microsandbox.snapshot-group/1" || string(group.Head) != "null" {
		return false
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "group.json":
			if !entry.Type().IsRegular() {
				return false
			}
		case ".group.lock":
			if !emptyCoordinationFile(entry) {
				return false
			}
		case ".msb-leases":
			// Retired snapshots leave hashed storage locks, never payloads.
			if !entry.IsDir() || !emptyStorageLeaseDirectory(filepath.Join(path, entry.Name())) {
				return false
			}
		case ".snapshot-deletions":
			if !entry.IsDir() {
				return false
			}
			deletions, err := os.ReadDir(filepath.Join(path, entry.Name()))
			if err != nil {
				return false
			}
			for _, deletion := range deletions {
				// Completed cleanup may leave its coordination lock, but no
				// intent directory or payload may be hidden by this exemption.
				if deletion.Name() != "coordination.lock" || !emptyCoordinationFile(deletion) {
					return false
				}
			}
		default:
			// Staging directories and all other entries are runtime state,
			// even when none of the immediate children is named snap_*.
			return false
		}
	}
	return true
}

func emptyCoordinationFile(entry fs.DirEntry) bool {
	info, err := entry.Info()
	return err == nil && info.Mode().IsRegular() && info.Size() == 0
}

func emptyStorageLeaseDirectory(path string) bool {
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		hash, lock := strings.CutSuffix(entry.Name(), ".lock")
		// The runtime hashes the protected basename as lowercase SHA-256 hex.
		// Only that exact filename and an empty regular file are coordination.
		if !lock || len(hash) != sha256.Size*2 || strings.Trim(hash, "0123456789abcdef") != "" || !emptyCoordinationFile(entry) {
			return false
		}
	}
	return true
}

func TestRuntimeStateForDetectsStorageLeaseLeftovers(t *testing.T) {
	const identity = "distributed-topic-tpc_smoke_leases-g1"
	// The two lease names left by the real runtime's round5 reset sweep.
	const firstHash = "ca44406bc5cb1288ac8e0f9525daa46f413d97c4b328ce7a9165e7fce4f2f687"
	const secondHash = "d95a8306502aaa3e43282c47f94f680fa152bc895e867ea45ed2dae1c5c19941"
	for _, tc := range []struct {
		name, entry, content string
		symlink, empty       bool
	}{
		{name: "real empty lease layout", empty: true},
		{name: "nonempty lease", entry: firstHash + ".lock", content: "retained bytes"},
		{name: "unrecognized empty file", entry: "unexpected.lock"},
		{name: "uppercase hash", entry: strings.ToUpper(firstHash) + ".lock"},
		{name: "short hash", entry: firstHash[1:] + ".lock"},
		{name: "nonhex hash", entry: "g" + firstHash[1:] + ".lock"},
		{name: "missing suffix", entry: firstHash},
		{name: "nested payload", entry: strings.Repeat("b", sha256.Size*2) + ".lock/rootfs.ext4", content: "disk bytes"},
		{name: "symlink lease", entry: strings.Repeat("b", sha256.Size*2) + ".lock", symlink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			group := filepath.Join(home, "snapshots", identity)
			for name, content := range map[string]string{
				"group.json":                            `{"schema":"microsandbox.snapshot-group/1","head":null}`,
				".group.lock":                           "",
				".snapshot-deletions/coordination.lock": "",
				".msb-leases/" + firstHash + ".lock":    "",
				".msb-leases/" + secondHash + ".lock":   "",
			} {
				path := filepath.Join(group, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.entry != "" {
				path := filepath.Join(group, ".msb-leases", tc.entry)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if tc.symlink {
					if err := os.Symlink(firstHash+".lock", path); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			found := runtimeStateFor(t, home, identity)
			if tc.empty {
				if len(found) != 0 {
					t.Fatalf("empty storage leases reported as runtime state: %v", found)
				}
			} else if !slices.Contains(found, group) {
				t.Fatalf("storage lease leftovers hidden from runtime state: %v", found)
			}
		})
	}
}

func TestRuntimeStateForDetectsSnapshotLeftovers(t *testing.T) {
	const identity = "distributed-topic-tpc_smoke_leftovers-g1"
	const emptyGroup = `{"schema":"microsandbox.snapshot-group/1","head":null}`
	for _, tc := range []struct {
		name, group, payload string
		empty                bool
	}{
		{name: "empty group", group: emptyGroup, empty: true},
		{name: "empty deletion coordination", group: emptyGroup, payload: ".snapshot-deletions/coordination.lock", empty: true},
		{name: "abandoned capture", group: emptyGroup, payload: ".capture-abandoned/snap_test/rootfs.ext4"},
		{name: "abandoned deletion", group: emptyGroup, payload: ".snapshot-deletions/delete-abandoned/payload/rootfs.ext4"},
		{name: "snapshot member", group: emptyGroup, payload: "snap_test/rootfs.ext4"},
		{name: "other payload", group: emptyGroup, payload: "rootfs.ext4"},
		{name: "group lock payload", group: emptyGroup, payload: ".group.lock"},
		{name: "deletion lock payload", group: emptyGroup, payload: ".snapshot-deletions/coordination.lock"},
		{name: "dangling head", group: `{"schema":"microsandbox.snapshot-group/1","head":"snap_missing"}`},
		{name: "missing head", group: `{"schema":"microsandbox.snapshot-group/1"}`},
		{name: "corrupt metadata", group: `{`},
		{name: "unknown schema", group: `{"schema":"unknown","head":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			group := filepath.Join(home, "snapshots", identity)
			if err := os.MkdirAll(group, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string]string{"group.json": tc.group, ".group.lock": ""} {
				if err := os.WriteFile(filepath.Join(group, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.payload != "" {
				payload := filepath.Join(group, tc.payload)
				if err := os.MkdirAll(filepath.Dir(payload), 0o700); err != nil {
					t.Fatal(err)
				}
				content := []byte("retained disk bytes")
				if tc.empty {
					content = nil
				}
				if err := os.WriteFile(payload, content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			found := runtimeStateFor(t, home, identity)
			if tc.empty {
				if len(found) != 0 {
					t.Fatalf("empty coordination reported as runtime state: %v", found)
				}
			} else if !slices.Contains(found, group) {
				t.Fatalf("snapshot leftovers hidden from runtime state: %v", found)
			}
		})
	}
}

// runtimeStateFor is every path under the runtime's home whose name carries
// the identity. A walk rather than a layout spelled out here: where the
// runtime keeps a sandbox's disk is its own business and has moved before.
// Directories the test cannot enter are skipped; their names were still read.
// An emptied snapshot group is skipped (emptiedSnapshotGroup).
func runtimeStateFor(t *testing.T, home, identity string) []string {
	t.Helper()

	var found []string
	err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if strings.Contains(entry.Name(), identity) {
			if entry.IsDir() && emptiedSnapshotGroup(path) {
				return fs.SkipDir
			}
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the runtime's home %s: %v", home, err)
	}
	return found
}

// nodeSandbox is the node's sandbox seam over the real manager, as the
// daemon's own adapter wires it (daemon/cmd/distributed-node's realManager),
// minus preparation: the smoke prepares and resets through the manager
// directly, and the node here only reconciles what is already running.
type nodeSandbox struct{ m *vm.Manager }

var _ node.SandboxManager = nodeSandbox{}

func (n nodeSandbox) Reconcile(ctx context.Context) ([]vm.Reconciled, error) {
	return n.m.Reconcile(ctx)
}

func (n nodeSandbox) Inventory(ctx context.Context) ([]vm.TopicResources, error) {
	return n.m.Inventory(ctx)
}

func (n nodeSandbox) ImageDigest(ctx context.Context, ref string) (string, error) {
	return n.m.ImageDigest(ctx, ref)
}

func (n nodeSandbox) GuestBaseVersion(topic string, generation uint64) string {
	return n.m.GuestBaseVersion(topic, generation)
}

func (n nodeSandbox) RemoveImage(ctx context.Context, ref string, force bool) error {
	return n.m.RemoveImage(ctx, ref, force)
}

func (nodeSandbox) Prepare(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, *vm.RegistryAuth, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return errNotInSmoke
}

func (nodeSandbox) SoftReset(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return errNotInSmoke
}

func (n nodeSandbox) State(ctx context.Context, topic string, generation uint64) (vm.State, error) {
	return n.m.State(ctx, topic, generation)
}

func (n nodeSandbox) Archive(ctx context.Context, topic string, generation uint64) error {
	return n.m.Archive(ctx, topic, generation)
}

func (n nodeSandbox) Delete(ctx context.Context, topic string, generation uint64) error {
	return n.m.Delete(ctx, topic, generation)
}

func (nodeSandbox) GuestArgv(string, uint64, []string, string, string, map[string]string) ([]string, bool) {
	return nil, false
}

func (n nodeSandbox) Sandboxed(topic string, generation uint64) bool {
	_, err := n.m.Sandbox(topic, generation)
	return err == nil
}

func (n nodeSandbox) GuestFiles(topic string, generation uint64) (node.GuestFiles, bool) {
	sb, err := n.m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewFiles(sb), true
}

func (n nodeSandbox) GuestShell(topic string, generation uint64) (guestshell.Shell, bool) {
	sb, err := n.m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}

func (n nodeSandbox) GuestRootShell(topic string, generation uint64) (node.RootShell, bool) {
	sb, err := n.m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}

func (n nodeSandbox) GuestRelay(topic string, generation uint64) (vm.RelayTarget, bool) {
	return n.m.GuestRelay(topic, generation)
}

func (n nodeSandbox) Detach(ctx context.Context) error { return n.m.Detach(ctx) }
