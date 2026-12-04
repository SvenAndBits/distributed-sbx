package doctor_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandboxcap"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The runtime checks, against a real socket.
//
// A real one, served by the real `diag.Server`, because the thing under test is
// two programs agreeing about a document: the node writes it and the doctor
// reads it. A stub server in this file would be this file agreeing with itself,
// and the field that got renamed on one side would still pass.

// serves starts a diagnostic socket where the user-scope node's would be, and
// answers with the report given.
func serves(t *testing.T, f *fixture, report diag.Report) {
	t.Helper()

	// Named in the daemon's own environment file, which is where the doctor
	// reads it from — this process's environment is deliberately not consulted,
	// so a `t.Setenv` here would name a socket the doctor never looks for.
	//
	// Named at all, rather than placed under the fixture's home, because a Unix
	// socket path is capped at about 104 bytes by the kernel and `t.TempDir()`
	// spends most of that on the test's own name.
	path := filepath.Join(t.TempDir(), "d.sock")

	env := filepath.Join(f.home, ".config", "distributed", "node.env")
	if err := setup.MergeEnv(env, map[string]string{diag.SocketEnv: path}); err != nil {
		t.Fatalf("name the socket in the daemon's environment: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	server := &diag.Server{Path: path, Facts: func() diag.Report { return report }, Listening: func() { close(ready) }}

	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()

	waitForSocket(t, ready, done)

	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("the diagnostic socket stopped badly: %v", err)
		}
	})
}

// waitForSocket awaits completed listening, not the filesystem entry created
// by bind before listen. A stopped server reports its actual startup failure.
func waitForSocket(t *testing.T, ready <-chan struct{}, done <-chan error) {
	t.Helper()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("the diagnostic socket stopped before listening: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the diagnostic socket never started listening")
	}
}

func TestAConnectedNodeSaysSo(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		NodeID:     "nod_abc",
		InstanceID: "ins_1",
		Version:    "7.2.0",
		StartedAt:  time.Now().Add(-time.Hour),
		Listener:   "127.0.0.1:29777",
		Hub:        "wss://hub.example/enroll",
		Connection: hublink.Connection{Connected: true, Since: time.Now().Add(-time.Hour), Attempts: 1},
	})

	report := f.check()
	wantStatus(t, result(t, report, "node.runtime.reachable"), doctor.Pass)
	wantStatus(t, result(t, report, "node.runtime.connection"), doctor.Pass)
}

// The finding the socket exists for: everything about the installation is
// right, the daemon is up, and it is reaching nothing. Nothing else on the
// machine can say this.
func TestANodeThatIsUpAndReachingNothing(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		NodeID:    "nod_abc",
		Version:   "7.2.0",
		StartedAt: time.Now().Add(-time.Hour),
		Listener:  "127.0.0.1:29777",
		Hub:       "wss://hub.example/enroll",
		Connection: hublink.Connection{
			Connected: false,
			Since:     time.Now().Add(-time.Minute),
			Attempts:  9,
			LastError: "dial tcp 10.0.0.1:443: connect: connection refused",
		},
	})

	got := result(t, f.check(), "node.runtime.connection")
	wantStatus(t, got, doctor.Fail)

	// The daemon's own sentence has to reach the operator: it is the whole
	// reason the socket carries it, and it is the difference between "the hub
	// refused this credential" and "nothing is answering at that address".
	evidence := strings.Join(got.Evidence, " ")
	if !strings.Contains(evidence, "connection refused") {
		t.Errorf("the daemon's last error is not reported: %v", got.Evidence)
	}
	if !strings.Contains(evidence, "9 connection attempt") {
		t.Errorf("the retry count is not reported: %v", got.Evidence)
	}
}

func TestANodeThatIsNotRunning(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	got := result(t, f.check(), "node.runtime.reachable")
	wantStatus(t, got, doctor.Warn)

	if got.Repair == nil || !strings.Contains(got.Repair.Command, "systemctl --user start") {
		t.Errorf("a node that is not running is not told how to start it: %+v", got.Repair)
	}
}

// A daemon started before the setting was last changed is bound to the old
// address, and both files look right.
func TestTheDaemonIsBoundSomewhereTheConfigurationDoesNotName(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": f.home,
		"DISTRIBUTED_ADDR":        "127.0.0.1:29777",
	})
	serves(t, f, diag.Report{
		Version:   "7.2.0",
		StartedAt: time.Now(),
		Listener:  "127.0.0.1:31000",
		Connection: hublink.Connection{
			Connected: true, Since: time.Now(), Attempts: 1,
		},
		Hub: "wss://hub.example/enroll",
	})

	got := result(t, f.check(), "node.runtime.listener")
	wantStatus(t, got, doctor.Fail)

	for _, address := range []string{"29777", "31000"} {
		if !strings.Contains(got.Observed, address) {
			t.Errorf("the finding does not name %s: %s", address, got.Observed)
		}
	}
	if got.Repair == nil || !got.Repair.EndsTerminals {
		t.Error("restarting the node to rebind does not say it ends terminals")
	}
}

// A configured address that asks for every interface is not satisfied by a
// daemon bound to loopback alone — and that is the exact shape of the fault
// this check exists for, a daemon started before the setting last changed.
func TestEveryInterfaceIsNotSatisfiedByLoopback(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": f.home,
		"DISTRIBUTED_ADDR":        ":29777",
	})
	serves(t, f, diag.Report{
		Version: "7.2.0", StartedAt: time.Now(), Listener: "127.0.0.1:29777",
		Hub:        "wss://hub.example/enroll",
		Connection: hublink.Connection{Connected: true, Since: time.Now(), Attempts: 1},
	})

	wantStatus(t, result(t, f.check(), "node.runtime.listener"), doctor.Fail)
}

// A daemon whose first attempt has not finished yet is starting, not failing.
// The attempt counter is incremented before the attempt it counts, so it reads
// 1 at this moment and a check on it reported a healthy node as broken.
func TestADaemonMidwayThroughItsFirstAttempt(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	serves(t, f, diag.Report{
		Version:   "7.2.0",
		StartedAt: time.Now(),
		Listener:  "127.0.0.1:29777",
		Hub:       "wss://hub.example/enroll",
		// One attempt started, none finished: no Since, no error, not up.
		Connection: hublink.Connection{Attempts: 1},
	})

	got := result(t, f.check(), "node.runtime.connection")
	wantStatus(t, got, doctor.Warn)
	if !strings.Contains(got.Observed, "not finished an attempt") {
		t.Errorf("a starting node reads as something else: %s", got.Observed)
	}
}

// The socket goes wherever the credential goes, because that is the directory
// the daemon makes at startup. Derived from the home instead, a node with
// DISTRIBUTED_CREDENTIALS set would be looked for in a directory nothing
// created and reported as not running.
func TestTheSocketFollowsTheCredential(t *testing.T) {
	f := newFixture(t)

	state := t.TempDir()
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": f.home,
		"DISTRIBUTED_CREDENTIALS": filepath.Join(state, "credentials.json"),
	})

	report := diag.Report{
		NodeID: "nod_abc", Version: "7.2.0", StartedAt: time.Now(),
		Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Connection: hublink.Connection{Connected: true, Since: time.Now(), Attempts: 1},
	}

	// Served at the credential's directory and named nowhere else: no override,
	// so the doctor has to derive this path the way the daemon does.
	path := diag.SocketPath(state)
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	server := &diag.Server{Path: path, Facts: func() diag.Report { return report }, Listening: func() { close(ready) }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, ready, done)
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stop diagnostic socket: %v", err)
		}
	})

	wantStatus(t, result(t, f.check(), "node.runtime.reachable"), doctor.Pass)
}

// The override an operator is told to set in the daemon's environment file has
// to be read from that file. Read from this process's own environment instead,
// a node whose unit moves its socket is looked for beside the credential and
// reported as not running — which is the very misreport the socket exists to
// remove, re-entered through the setting the documentation invites.
func TestTheOverrideIsReadFromTheDaemonsEnvironment(t *testing.T) {
	f := newFixture(t)

	// Somewhere neither the credential's directory nor this process's
	// environment would ever suggest.
	elsewhere := filepath.Join(t.TempDir(), "d.sock")
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": f.home,
		diag.SocketEnv:            elsewhere,
	})

	report := diag.Report{
		NodeID: "nod_abc", Version: "7.2.0", StartedAt: time.Now(),
		Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Connection: hublink.Connection{Connected: true, Since: time.Now(), Attempts: 1},
	}

	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	server := &diag.Server{Path: elsewhere, Facts: func() diag.Report { return report }, Listening: func() { close(ready) }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, ready, done)
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stop diagnostic socket: %v", err)
		}
	})

	got := result(t, f.check(), "node.runtime.reachable")
	wantStatus(t, got, doctor.Pass)
	if !strings.Contains(got.Observed, "nod_abc") {
		t.Errorf("the doctor did not reach the socket the unit names: %s", got.Observed)
	}
}

// The three ways an operator writes an address that come back different from
// the kernel. A doctor that compared strings would report a fault on every one.
func TestTheAddressesThatAgreeWithoutMatching(t *testing.T) {
	for _, agree := range []struct{ configured, bound string }{
		{"127.0.0.1:29777", "127.0.0.1:29777"},
		{"127.0.0.1:0", "127.0.0.1:41234"},
		{":29777", "[::]:29777"},
		{":29777", "0.0.0.0:29777"},
		{"localhost:29777", "127.0.0.1:29777"},
	} {
		t.Run(agree.configured+" vs "+agree.bound, func(t *testing.T) {
			f := newFixture(t)
			node(f, setup.User, map[string]string{
				"DISTRIBUTED_PROJECT_DIR": f.home,
				"DISTRIBUTED_ADDR":        agree.configured,
			})
			serves(t, f, diag.Report{
				Version: "7.2.0", StartedAt: time.Now(), Listener: agree.bound,
				Hub:        "wss://hub.example/enroll",
				Connection: hublink.Connection{Connected: true, Since: time.Now(), Attempts: 1},
			})

			wantStatus(t, result(t, f.check(), "node.runtime.listener"), doctor.Pass)
		})
	}
}

// A socket that is there and will not answer is a daemon that is up and
// wedged, which is a different thing from one that is down — and the doctor
// must not report the second when it found the first.
func TestASocketThatWillNotAnswer(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	// A real listening socket at the right path that accepts and says nothing.
	path := filepath.Join(f.home, ".distributed", diag.SocketName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("make the socket's directory: %v", err)
	}
	var config net.ListenConfig

	listener, err := config.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			// Accepted and held: the doctor's own timeout is what has to end
			// this, which is the behaviour being asserted.
			_ = conn
		}
	}()

	got := result(t, f.check(), "node.runtime.reachable")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "would not answer") {
		t.Errorf("a wedged daemon reads as something else: %s", got.Observed)
	}
}

// The node writes this document and the doctor reads it. If the two ever stop
// agreeing about a field name, every check above still passes on zero values —
// so the shape is asserted directly, against JSON produced by the server.
func TestTheDocumentTheNodeWritesIsTheOneTheDoctorReads(t *testing.T) {
	want := diag.Report{
		NodeID:     "nod_abc",
		InstanceID: "ins_1",
		Version:    "7.2.0",
		StartedAt:  time.Now().Truncate(time.Second),
		Listener:   "127.0.0.1:29777",
		Hub:        "wss://hub.example/enroll",
		Connection: hublink.Connection{
			Connected: true, Since: time.Now().Truncate(time.Second), Attempts: 3,
		},
	}

	dir := t.TempDir()
	// Caller validation: only the re-executed startup-failure regression uses an invalid parent.
	if os.Getenv(diagnosticStartupFailureEnv) == "1" {
		dir = "not-directory"
		if err := os.WriteFile(dir, []byte("diagnostic fixture parent"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() {
			t.Fatal("diagnostic fixture parent must be a regular file")
		}
	}
	path := filepath.Join(dir, diag.SocketName)
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	server := &diag.Server{Path: path, Facts: func() diag.Report { return want }, Listening: func() { close(ready) }}
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(ctx)
		// Startup failure may already have been received by waitForSocket before cleanup joins.
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stop diagnostic socket: %v", err)
		}
	})

	waitForSocket(t, ready, done)

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer

			return dialer.DialContext(ctx, "unix", path)
		},
	}}

	response, err := client.Get("http://node/") //nolint:noctx // t.Context is on the dialer
	if err != nil {
		t.Fatalf("ask the socket: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	var got diag.Report
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if got.NodeID != want.NodeID || got.InstanceID != want.InstanceID ||
		got.Version != want.Version || got.Listener != want.Listener || got.Hub != want.Hub {
		t.Errorf("the document lost a field in transit:\n got %+v\nwant %+v", got, want)
	}
	if got.Connection.Connected != want.Connection.Connected ||
		got.Connection.Attempts != want.Connection.Attempts {
		t.Errorf("the connection state did not survive: %+v", got.Connection)
	}
	if !got.StartedAt.Equal(want.StartedAt) {
		t.Errorf("StartedAt is %s, want %s", got.StartedAt, want.StartedAt)
	}
}

const diagnosticStartupFailureEnv = "DISTRIBUTED_TEST_DOCTOR_DIAGNOSTIC_STARTUP_FAILURE"

func TestDiagnosticDocumentFixtureExitsAfterStartupFailure(t *testing.T) {
	const processBudget = 10 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), processBudget)
	defer cancel()
	command := exec.CommandContext(ctx, self(t),
		"-test.run=^TestTheDocumentTheNodeWritesIsTheOneTheDoctorReads$",
		"-test.count=1", "-test.timeout=20m", "-test.v")
	command.Dir = t.TempDir()
	command.Env = append(os.Environ(), diagnosticStartupFailureEnv+"=1")
	output, err := command.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("diagnostic fixture did not exit within %s: %v\n%s", processBudget, ctx.Err(), output)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("diagnostic fixture exit = %v; output:\n%s", err, output)
	}
	for _, want := range []string{
		"the diagnostic socket stopped before listening: diag: look at not-directory/" + diag.SocketName,
		"not a directory",
	} {
		if !strings.Contains(string(output), want) {
			t.Fatalf("diagnostic fixture output must contain %q:\n%s", want, output)
		}
	}
}

// The node's own answer about sandboxing, read off the socket rather than
// probed by this process: the daemon's user and groups are the ones that count.
func TestANodeThatCanSandboxSaysSo(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		Version: "7.2.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Sandbox: protocol.SandboxCapability{Supported: true, Healthy: true},
	})

	got := result(t, f.check(), "node.runtime.sandbox")
	wantStatus(t, got, doctor.Pass)
	if got.Repair != nil {
		t.Errorf("a healthy sandbox proposes a repair: %+v", got.Repair)
	}
}

func TestANodeOutsideTheKVMGroupIsPutInItAndItsManagerRestarted(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		Version: "7.2.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Sandbox: protocol.SandboxCapability{
			Supported: true,
			Reason:    "virtualization is unavailable: /dev/kvm cannot be opened: permission denied — " + sandboxcap.KVMGroupHint,
		},
	})

	got := result(t, f.check(), "node.runtime.sandbox")
	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Remedy != doctor.JoinKVMGroup || !got.Repair.NeedsPrivilege || !got.Repair.EndsTerminals {
		t.Fatalf("the finding proposes %+v", got.Repair)
	}
	// The user unit's node inherits its groups from the operator's user
	// manager, so that is what the typed line restarts — not the node's unit.
	want := "sudo usermod -aG kvm op && sudo systemctl restart user@1000.service"
	if got.Repair.Command != want {
		t.Errorf("the typed repair is %q, want %q", got.Repair.Command, want)
	}

	lines := []string{"sudo -n usermod -aG kvm op", "sudo -n systemctl restart user@1000.service"}
	for _, line := range lines {
		f.says(line, "")
	}
	fixed := fixed(t, f, []string{"node.runtime.sandbox"}, agreed())
	if o := outcome(t, fixed, "node.runtime.sandbox"); o.Did != doctor.Applied {
		t.Fatalf("the repair was not applied: %s %s", o.Did, o.Why)
	}
	for _, line := range lines {
		if !f.ran(line) {
			t.Errorf("%q was not run; the machine was asked %v", line, f.asked)
		}
	}
	if f.ran("systemctl --user restart distributed-node") {
		t.Error("the node's own unit was restarted, which would bring it back with the old groups")
	}
}

func TestAnUnavailableSandboxForAnotherReasonHasNoRepair(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		Version: "7.2.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Sandbox: protocol.SandboxCapability{Supported: true, Reason: "the sandbox runtime is not on this machine"},
	})

	got := result(t, f.check(), "node.runtime.sandbox")
	wantStatus(t, got, doctor.Warn)
	if got.Repair != nil {
		t.Errorf("a missing runtime proposes %+v", got.Repair)
	}
	if !strings.Contains(got.Observed, "the sandbox runtime is not on this machine") {
		t.Errorf("the daemon's reason is not reported: %q", got.Observed)
	}
}

func TestAnUnsupportedSandboxPlatformCanRunNoTopic(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		Version: "7.2.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Sandbox: protocol.SandboxCapability{Reason: "Intel macOS is unsupported; sandboxing needs Apple Silicon"},
	})

	got := result(t, f.check(), "node.runtime.sandbox")
	wantStatus(t, got, doctor.Warn)
	if got.Repair != nil {
		t.Errorf("an unsupported platform proposes %+v", got.Repair)
	}
}

func TestANodeThatDoesNotReportSandboxingIsSaidSo(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{Version: "7.1.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll"})

	got := result(t, f.check(), "node.runtime.sandbox")
	wantStatus(t, got, doctor.Warn)
	if got.Repair != nil {
		t.Errorf("an old node proposes %+v", got.Repair)
	}
}

func TestASystemNodeOutsideTheKVMGroupIsRepairedThroughSudo(t *testing.T) {
	f := newFixture(t)
	node(f, setup.System, map[string]string{})
	childSays(t, f, "sudo -n "+self(t)+" check-system --json", doctor.Report{
		Installations: []doctor.Installation{{
			Component: doctor.Node, Present: true, Version: "7.2.0",
			Service: &doctor.Service{Active: setup.System, Env: map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home}},
		}},
		Results: []doctor.Result{{
			Check: "node.runtime.sandbox", Component: doctor.Node, Status: doctor.Warn,
			Observed: "Sandboxing is unavailable.", Expected: "it is",
			Repair: &doctor.Repair{
				What: "put distributed in the kvm group", NeedsPrivilege: true, EndsTerminals: true,
				Command: "sudo usermod -aG kvm distributed && sudo systemctl restart distributed-node",
				Remedy:  doctor.JoinKVMGroup,
			},
		}},
	})
	lines := []string{
		"sudo -n usermod -aG kvm distributed",
		"sudo -n systemctl restart distributed-node",
		"sudo -n " + self(t) + " wait-system node",
	}
	for _, line := range lines {
		f.says(line, "")
	}

	got := fixed(t, f, nil, agreed())
	if o := outcome(t, got, "node.runtime.sandbox"); o.Did != doctor.Applied {
		t.Fatalf("the repair was not applied: %s %s", o.Did, o.Why)
	}
	for _, line := range lines {
		if !f.ran(line) {
			t.Errorf("%q was not run; the machine was asked %v", line, f.asked)
		}
	}
}

// A doctor run from a terminal inside the operator's user manager would be
// stopped by the manager's restart, so it prints the line and does not run it.
func TestInsideTheUserManagerTheRepairIsPrintedNotRun(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	f.write(filepath.Join(f.root, "proc", "self", "cgroup"),
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-org.gnome.Terminal.slice/vte-spawn-1.scope\n")
	serves(t, f, diag.Report{
		Version: "7.2.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Sandbox: protocol.SandboxCapability{Supported: true, Reason: "/dev/kvm cannot be opened — " + sandboxcap.KVMGroupHint},
	})

	report := f.check()
	got := result(t, report, "node.runtime.sandbox")
	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Apply != nil || got.Repair.Remedy != "" {
		t.Fatalf("the finding proposes %+v", got.Repair)
	}

	// What the operator reads, in the terminal the restart would end: the
	// group change, and the manager restart only as something to run from
	// an ssh or console login — never as the line to type here, and never a
	// log-out, which does not restart a lingering manager.
	var rendered strings.Builder
	if err := doctor.RenderCheck(&rendered, report, false); err != nil {
		t.Fatal(err)
	}
	shown := rendered.String()
	for _, want := range []string{"sudo usermod -aG kvm op", "from an ssh or console login", "sudo systemctl restart user@1000.service", "or reboot"} {
		if !strings.Contains(shown, want) {
			t.Errorf("the report does not say %q:\n%s", want, shown)
		}
	}
	if strings.Contains(shown, "&& sudo systemctl restart user@") {
		t.Errorf("the report offers the restart as the line to type here:\n%s", shown)
	}
}

func TestAnUntaggedBuildIsAFindingWithoutARemedy(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")
	serves(t, f, diag.Report{
		Version: "7.2.0", Listener: "127.0.0.1:29777", Hub: "wss://hub.example/enroll",
		Sandbox: protocol.SandboxCapability{Reason: sandboxcap.UnsupportedBuildReason},
	})

	got := result(t, f.check(), "node.runtime.sandbox")
	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Apply != nil || got.Repair.Remedy != "" {
		t.Errorf("an untagged build proposes %+v", got.Repair)
	}
}
