package node_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// The guest sshd's node side, over the recording sandbox: the manager's sshd
// start and its relay dial are the VM boundary and are scripted; the node's
// environment composition, readiness, idle accounting and HTTP routes are real,
// and the "guest sshd" is a real loopback echo listener.

const sshdTestKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGb2mWZq2P0b0sN1o0wq9mNnqXz9H2q8b1c1v4o1JXqK"

type ensureCall struct {
	topic      string
	generation uint64
	key        string
	env        map[string]string
	startDir   string
}

// sshdSandbox is the recording sandbox with the guest sshd seams.
type sshdSandbox struct {
	*recordingSandbox

	mu        sync.Mutex
	ensured   []ensureCall
	ensureErr error
	// sshd is the loopback listener that stands in for the guest's sshd on
	// vm.GuestSSHDPort.
	sshd    string
	targets []*sshdTarget
}

func (s *sshdSandbox) EnsureGuestSSHD(_ context.Context, topic string, generation uint64, key string, env map[string]string, startDir string) (vm.GuestSSHD, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensured = append(s.ensured, ensureCall{topic: topic, generation: generation, key: key, env: maps.Clone(env), startDir: startDir})
	if s.ensureErr != nil {
		return vm.GuestSSHD{}, s.ensureErr
	}
	return vm.GuestSSHD{User: "agent", HostKeys: []string{"ssh-ed25519 AAAAhost"}}, nil
}

func (s *sshdSandbox) lastEnsure(t *testing.T) ensureCall {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ensured) == 0 {
		t.Fatal("the node did not ask the manager to start the guest sshd")
	}
	return s.ensured[len(s.ensured)-1]
}

func (s *sshdSandbox) GuestRelay(topic string, generation uint64) (vm.RelayTarget, bool) {
	if !s.Sandboxed(topic, generation) {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	target := &sshdTarget{address: s.sshd}
	s.targets = append(s.targets, target)
	return target, true
}

// stopVM is the manager stopping the topic's VM run: like the real manager's
// Archive, SoftReset, Delete and ForceStop, it closes every relay target of
// the run, which aborts their connections.
func (s *sshdSandbox) stopVM(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	targets := append([]*sshdTarget(nil), s.targets...)
	s.mu.Unlock()
	for _, target := range targets {
		if err := target.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

type sshdTarget struct {
	address string
	mu      sync.Mutex
	closed  bool
	conns   []net.Conn
}

func (g *sshdTarget) Confirm(_ context.Context, port int) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return "", net.ErrClosed
	}
	if port != vm.GuestSSHDPort || g.address == "" {
		return "", errors.New("guest port not listening")
	}
	return g.address, nil
}

func (g *sshdTarget) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, errors.Join(net.ErrClosed, conn.Close())
	}
	g.conns = append(g.conns, conn)
	return conn, nil
}

func (g *sshdTarget) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	var errs []error
	for _, conn := range g.conns {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// echoListener is a loopback TCP server that sends back what it reads.
func echoListener(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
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

// sshdTopicNode is a node with one ready sandboxed topic whose project declares
// an environment, its terminal shell running on this machine.
func sshdTopicNode(t *testing.T, topic string, cfg node.Config) (*node.Node, *sshdSandbox) {
	t.Helper()
	fake := &sshdSandbox{recordingSandbox: newRecordingSandbox(), sshd: echoListener(t)}
	fake.guestShell = hostShell{}
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	cfg.Env = append([]string{"PATH=" + os.Getenv("PATH")}, cfg.Env...)
	n := nodeWith(t, cfg)
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	prepareSandboxLifecycle(t, n, topic, declaredCheckout(t))
	drainGuestCalls(fake.recordingSandbox)
	return n, fake
}

// An SSH session gets the environment a hub terminal of the same topic gets:
// the declared environment, the hub's relay environment, the endpoint and the
// topic's own Vault and MCP credentials, and starts in the terminal's
// directory. Only TERM and COLORTERM are left to the SSH client.
func TestAGuestSSHDSessionGetsTheEnvironmentOfATerminal(t *testing.T) {
	t.Parallel()
	const topic = "tpc_sshd_env"
	n, fake := sshdTopicNode(t, topic, node.Config{})
	relay := map[string]string{"PUBLIC_URL": "https://app.topic.relay.example:31000"}

	term, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shellsOf("/bin/sh", "-l"), GuestEnv: relay})
	if err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}
	terminal := awaitGuestCall(t, fake.recordingSandbox)

	access, err := n.EnsureGuestSSHD(t.Context(), topic, sshdTestKey, relay)
	if err != nil {
		t.Fatalf("EnsureGuestSSHD: %v", err)
	}
	if access.User != "agent" || len(access.HostKeys) != 1 {
		t.Fatalf("access = %+v, want the manager's user and host key", access)
	}
	call := fake.lastEnsure(t)
	if call.topic != topic || call.generation != 1 || call.key != sshdTestKey {
		t.Fatalf("ensure call = %s/%d key %q", call.topic, call.generation, call.key)
	}
	if call.startDir != terminal.cwd {
		t.Fatalf("SSH start directory %q, a terminal starts in %q", call.startDir, terminal.cwd)
	}
	got := maps.Clone(call.env)
	vault, mcp := got[node.VaultTokenEnv], got[node.MCPTokenEnv]
	if vault == "" || mcp == "" {
		t.Fatalf("the session has no Vault (%q) or MCP (%q) credential", vault, mcp)
	}
	delete(got, node.VaultTokenEnv)
	delete(got, node.MCPTokenEnv)
	// What the terminal's guest wrapper composes from the same inputs.
	want := vm.GuestEnv(terminal.endpoint, "", "", "", "", terminal.declared)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SSH session environment\n got %v\nwant %v", got, want)
	}
	if got["PUBLIC_URL"] != relay["PUBLIC_URL"] || got["TIER"] != "paid" {
		t.Fatalf("SSH session environment %v lacks the relay or declared variables", got)
	}
	// The credentials are the terminal's own, not a second binding.
	typeInto(t, n, term.ID, "test \"$DISTRIBUTED_VAULT_TOKEN\" = '"+vault+"' && test \"$DISTRIBUTED_MCP_TOKEN\" = '"+mcp+"' && printf '__same_%s\\n' creds\n")
	waitForTerminalScreen(t, n, term.ID, "__same_creds")
}

// An image without sshd fails the connect with the named error and raises a
// topic notice; the next successful connect clears it. A successful connect
// with no standing notice sends nothing.
func TestAMissingGuestSSHDRaisesANoticeThatASuccessClears(t *testing.T) {
	t.Parallel()
	const topic = "tpc_sshd_missing"
	notices := make(chan protocol.Notice, 4)
	n, fake := sshdTopicNode(t, topic, node.Config{AnnounceNotice: func(notice protocol.Notice) { notices <- notice }})

	if _, err := n.EnsureGuestSSHD(t.Context(), topic, sshdTestKey, nil); err != nil {
		t.Fatalf("EnsureGuestSSHD: %v", err)
	}
	assertQuiet(t, notices)

	fake.mu.Lock()
	fake.ensureErr = vm.ErrGuestSSHDMissing
	fake.mu.Unlock()
	if _, err := n.EnsureGuestSSHD(t.Context(), topic, sshdTestKey, nil); !errors.Is(err, node.ErrGuestSSHDMissing) {
		t.Fatalf("EnsureGuestSSHD = %v, want ErrGuestSSHDMissing", err)
	}
	raised := awaitCall(t, notices)
	if raised.TopicID != topic || raised.Source != "sshd" || raised.Cleared || raised.Title != "Sandbox image has no sshd" {
		t.Fatalf("notice = %+v", raised)
	}

	fake.mu.Lock()
	fake.ensureErr = nil
	fake.mu.Unlock()
	if _, err := n.EnsureGuestSSHD(t.Context(), topic, sshdTestKey, nil); err != nil {
		t.Fatalf("EnsureGuestSSHD: %v", err)
	}
	cleared := awaitCall(t, notices)
	if cleared.TopicID != topic || cleared.Source != raised.Source || cleared.Key != raised.Key || !cleared.Cleared {
		t.Fatalf("notice after success = %+v, want the same notice cleared", cleared)
	}
	if _, err := n.EnsureGuestSSHD(t.Context(), topic, sshdTestKey, nil); err != nil {
		t.Fatalf("EnsureGuestSSHD: %v", err)
	}
	assertQuiet(t, notices)
}

// An image whose login user is locked for SSH login fails the connect with
// the named error, naming the user and the fix, and raises its own notice.
func TestALockedGuestSSHDUserRaisesANotice(t *testing.T) {
	t.Parallel()
	const topic = "tpc_sshd_locked"
	notices := make(chan protocol.Notice, 4)
	n, fake := sshdTopicNode(t, topic, node.Config{AnnounceNotice: func(notice protocol.Notice) { notices <- notice }})

	fake.mu.Lock()
	fake.ensureErr = vm.GuestSSHDUserLockedError{User: "agent"}
	fake.mu.Unlock()
	_, err := n.EnsureGuestSSHD(t.Context(), topic, sshdTestKey, nil)
	if !errors.Is(err, node.ErrGuestSSHDUserLocked) || !strings.Contains(err.Error(), "usermod -p '*' agent") {
		t.Fatalf("EnsureGuestSSHD = %v, want ErrGuestSSHDUserLocked naming the fix", err)
	}
	raised := awaitCall(t, notices)
	if raised.TopicID != topic || raised.Source != "sshd" || raised.Key != "locked" || raised.Cleared || !strings.Contains(raised.Detail, "usermod -p '*'") {
		t.Fatalf("notice = %+v", raised)
	}
}

// A topic without a ready sandbox is refused before anything reaches the guest.
func TestAGuestSSHDOnATopicWithoutAReadySandboxIsRefused(t *testing.T) {
	t.Parallel()
	n, fake := sshdTopicNode(t, "tpc_sshd_ready", node.Config{})
	if _, err := n.EnsureGuestSSHD(t.Context(), "tpc_unknown", sshdTestKey, nil); !errors.Is(err, node.ErrSandboxNotReady) {
		t.Fatalf("EnsureGuestSSHD = %v, want ErrSandboxNotReady", err)
	}
	if _, err := n.DialGuestSSHD(t.Context(), "tpc_unknown"); !errors.Is(err, node.ErrSandboxNotReady) {
		t.Fatalf("DialGuestSSHD = %v, want ErrSandboxNotReady", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.ensured) != 0 {
		t.Fatalf("the manager was asked %d times", len(fake.ensured))
	}
}

// sshdServer is the node's hub API on loopback, as the tunnel reaches it.
func sshdServer(t *testing.T, n *node.Node) string {
	t.Helper()
	server := httptest.NewServer((&httpapi.Server{Node: n, Token: "sshd-test"}).Handler())
	t.Cleanup(server.Close)
	return server.URL
}

func dialSSHDStream(t *testing.T, base, topic string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	//nolint:bodyclose // an upgraded dial leaves no body; a refused one is read by the caller
	return websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(base, "http")+"/topics/"+topic+"/sshd/stream", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer sshd-test"}},
	})
}

// Through the node's HTTP routes: ensure answers the access, the stream echoes
// bytes through the guest port, an open stream keeps the topic from idle stop,
// and a VM stop ends the stream and releases the topic to idle stop.
func TestAGuestSSHDStreamHoldsIdleStopUntilTheVMStops(t *testing.T) {
	t.Parallel()
	const topic = "tpc_sshd_stream"
	n, fake := sshdTopicNode(t, topic, node.Config{})
	base := sshdServer(t, n)

	body, err := json.Marshal(protocol.GuestSSHDEnsureCommand{TopicID: topic, AuthorizedKey: sshdTestKey})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/topics/"+topic+"/sshd", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer sshd-test")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var access protocol.GuestSSHDAccess
	if err := json.NewDecoder(response.Body).Decode(&access); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || access.User != "agent" {
		t.Fatalf("ensure = %d %+v", response.StatusCode, access)
	}

	conn, _, err := dialSSHDStream(t, base, topic)
	if err != nil {
		t.Fatalf("dial stream: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	stream := websocket.NetConn(t.Context(), conn, websocket.MessageBinary)
	if _, err := stream.Write([]byte("SSH-2.0-test\r\n")); err != nil {
		t.Fatal(err)
	}
	echoed := make([]byte, len("SSH-2.0-test\r\n"))
	if _, err := io.ReadFull(stream, echoed); err != nil || string(echoed) != "SSH-2.0-test\r\n" {
		t.Fatalf("echo %q: %v", echoed, err)
	}

	// Well past the threshold, twice: the open stream is activity.
	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t0.Add(2*idleThreshold), idleThreshold)
	assertQuiet(t, fake.archives)

	// The VM stops under the stream: the guest connection is aborted and the
	// stream ends at the client.
	fake.stopVM(t)
	readErr := make(chan error, 1)
	go func() { _, err := stream.Read(make([]byte, 1)); readErr <- err }()
	select {
	case err := <-readErr:
		if err == nil {
			t.Fatal("the stream read data after the VM stopped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream stayed open after the VM stopped")
	}

	// With the stream gone the topic idles and is stopped after the threshold.
	// The node's handler releases the stream after the client sees it end.
	deadline := time.Now().Add(5 * time.Second)
	for {
		n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
		n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
		select {
		case got := <-fake.archives:
			if got != topic {
				t.Fatalf("archived %q, want %s", got, topic)
			}
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the topic was not idle-stopped after its stream ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A stream to a topic whose guest sshd is not listening, or whose sandbox is
// not ready, is refused with 409 before the upgrade; an image without sshd is
// 424 on the ensure route.
func TestTheGuestSSHDRoutesRefuseWithDistinctStatuses(t *testing.T) {
	t.Parallel()
	const topic = "tpc_sshd_refused"
	n, fake := sshdTopicNode(t, topic, node.Config{})
	base := sshdServer(t, n)
	fake.mu.Lock()
	fake.sshd = ""
	fake.mu.Unlock()

	for _, target := range []string{topic, "tpc_unknown"} {
		_, response, err := dialSSHDStream(t, base, target)
		if err == nil || response == nil || response.StatusCode != http.StatusConflict {
			t.Fatalf("stream to %s: %v %v, want 409", target, response, err)
		}
	}

	body, err := json.Marshal(protocol.GuestSSHDEnsureCommand{TopicID: topic, AuthorizedKey: sshdTestKey})
	if err != nil {
		t.Fatal(err)
	}
	for _, imageErr := range []error{vm.ErrGuestSSHDMissing, vm.GuestSSHDUserLockedError{User: "agent"}} {
		fake.mu.Lock()
		fake.ensureErr = imageErr
		fake.mu.Unlock()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/topics/"+topic+"/sshd", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer sshd-test")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var refused protocol.ErrorResponse
		decodeErr := json.NewDecoder(response.Body).Decode(&refused)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusFailedDependency || decodeErr != nil || !strings.Contains(refused.Error, imageErr.Error()) {
			t.Fatalf("ensure with %v = %d %q (%v), want 424 naming the cause", imageErr, response.StatusCode, refused.Error, decodeErr)
		}
	}
	for path, want := range map[string]int{"tpc_unknown": http.StatusBadRequest} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/topics/"+path+"/sshd", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer sshd-test")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("ensure %s = %d, want %d", path, response.StatusCode, want)
		}
	}
}
