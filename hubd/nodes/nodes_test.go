package nodes_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const testTimeout = 10 * time.Second

// These tests run the whole relationship: a real node API, the node's real
// link, a real WebSocket, the real enrollment endpoint, a real SQLite store and
// the real tunnel. Enrollment is the one exchange where the two ends have to
// agree exactly, so testing it against anything less than the other end would
// be testing this file's idea of the other end.

// fleet is a hub with nothing enrolled yet.
type fleet struct {
	t        *testing.T
	store    *store.Store
	registry *nodes.Registry
	// broken makes this hub answer with the one that cannot open a port, which
	// is how a hub-side failure is provoked without a mock.
	broken *atomic.Bool
	url    string
	client *http.Client
}

func hub(t *testing.T) *fleet {
	t.Helper()

	db := storetest.Open(t)

	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)

	enroller := &nodes.Enroller{Store: db, Registry: registry, Logger: quiet()}
	// The same hub, unable to open a port: an address it cannot bind. Which of
	// the two answers is decided per request rather than by editing the one in
	// use, because the enroller is being read by a live connection at the time.
	unwell := &nodes.Enroller{
		Store: db, Registry: registry, Host: "192.0.2.1", Logger: quiet(),
	}
	broken := &atomic.Bool{}

	mux := http.NewServeMux()
	mux.HandleFunc(nodes.Path, func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() {
			unwell.ServeHTTP(w, r)

			return
		}
		enroller.ServeHTTP(w, r)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return &fleet{
		t:        t,
		store:    db,
		registry: registry,
		broken:   broken,
		url:      "ws" + strings.TrimPrefix(server.URL, "http") + nodes.Path,
		client:   server.Client(),
	}
}

func quiet() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// token mints an enrollment token the way the hub's UI would.
func (f *fleet) token() string {
	f.t.Helper()

	issued, err := f.store.CreateEnrollmentToken(f.t.Context(), store.TokenGrant{})
	if err != nil {
		f.t.Fatalf("create token: %v", err)
	}

	return issued.Token
}

// nodeAPI stands in for a node daemon's own HTTP API.
func nodeAPI(t *testing.T, handle http.HandlerFunc) string {
	t.Helper()

	server := httptest.NewServer(handle)
	t.Cleanup(server.Close)

	return strings.TrimPrefix(server.URL, "http://")
}

// link runs a node against the hub and returns the identity the hub gave it,
// along with the way to disconnect it.
func (f *fleet) link(name, secret, target, token string) (string, context.CancelFunc) {
	f.t.Helper()

	ctx, cancel := context.WithCancel(f.t.Context())

	enrolled := make(chan string, 1)
	stopped := make(chan error, 1)

	node := &hublink.Link{
		Hub:            f.url,
		Target:         target,
		Token:          secret,
		CredentialPath: filepath.Join(f.t.TempDir(), "credentials.json"),
		Describe: protocol.EnrollRequest{
			InstanceID: "ins_test",
			Name:       name,
			Platform:   "linux/amd64",
			Version:    "test",
			Token:      token,
		},
		Enrolled: func(id string) { enrolled <- id },
		Logger:   quiet(),
	}

	go func() { stopped <- node.Run(ctx) }()

	f.t.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			// Link.Run treats caller cancellation as a successful shutdown.
			if err != nil {
				f.t.Errorf("stop node link: %v", err)
			}
		case <-time.After(testTimeout):
			f.t.Error("the node never stopped")
		}
	})

	select {
	case id := <-enrolled:
		return id, cancel
	case err := <-stopped:
		f.t.Fatalf("the node never enrolled: %v", err)
	case <-time.After(testTimeout):
		f.t.Fatal("the node never enrolled")
	}

	return "", cancel
}

// reach makes a request to a connected node through its tunnel, the way the
// hub's API proxy will.
func (f *fleet) reach(id, path string) (int, string) {
	f.t.Helper()

	connected, ok := f.awaitConnection(id)
	if !ok {
		f.t.Fatalf("node %s is not connected", id)
	}

	ctx, cancel := context.WithTimeout(f.t.Context(), testTimeout)
	defer cancel()

	url := connected.BaseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		f.t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+connected.Token)

	res, err := f.client.Do(req)
	if err != nil {
		f.t.Fatalf("reach node: %v", err)
	}
	defer func() { _ = res.Body.Close() }()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		f.t.Fatalf("read body: %v", err)
	}

	return res.StatusCode, string(body)
}

// awaitConnection waits for the registry to hold a node. Enrollment finishes on
// the node's side one message before it does on the hub's, so a test that
// looked once would be asserting on which of the two got there first.
func (f *fleet) awaitConnection(id string) (nodes.Connected, bool) {
	f.t.Helper()

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if connected, ok := f.registry.Get(id); ok {
			return connected, true
		}
		time.Sleep(10 * time.Millisecond)
	}

	return nodes.Connected{}, false
}

func (f *fleet) awaitDisconnection(id string) bool {
	f.t.Helper()

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if _, ok := f.registry.Get(id); !ok {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}

	return false
}

// The whole point of the exercise: after enrolling, the hub reaches the node's
// own API by making an ordinary HTTP request to a local port.
func TestAnEnrolledNodeIsReachableOnALocalPort(t *testing.T) {
	f := hub(t)

	target := nodeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s said %s", r.Header.Get("Authorization"), r.URL.Path)
	})

	id, _ := f.link("workstation", f.token(), target, "nodetoken")

	status, body := f.reach(id, "/topics")
	if status != http.StatusOK {
		t.Errorf("status %d, want 200", status)
	}
	if want := "Bearer nodetoken said /topics"; body != want {
		t.Errorf("body %q, want %q", body, want)
	}
}

// The node's bearer token is the hub's alone. It comes over the enrollment
// socket and stays in memory, because it is only true for as long as this
// connection is.
func TestTheNodesTokenIsHeldInMemoryAndNotInTheStore(t *testing.T) {
	f := hub(t)

	id, _ := f.link("workstation", f.token(), nodeAPI(t, http.NotFound), "secrettoken")

	connected, ok := f.awaitConnection(id)
	if !ok {
		t.Fatal("the node never appeared in the registry")
	}
	if connected.Token != "secrettoken" {
		t.Errorf("registry holds token %q, want %q", connected.Token, "secrettoken")
	}

	record, err := f.store.Node(t.Context(), id)
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if record == nil {
		t.Fatal("the node was not recorded")
	}

	// The record is what a browser is allowed to see, so nothing on it may
	// carry the node's key to its own API.
	if strings.Contains(fmt.Sprintf("%+v", *record), "secrettoken") {
		t.Errorf("the node record carries the token: %+v", *record)
	}
}

// A dropped tunnel leaves nothing behind, and the record says when it ended
// rather than when it began.
func TestADisconnectedNodeLeavesTheRegistryAndIsMarkedSeen(t *testing.T) {
	f := hub(t)

	id, disconnect := f.link("workstation", f.token(), nodeAPI(t, http.NotFound), "t")

	connected, ok := f.awaitConnection(id)
	if !ok {
		t.Fatal("the node never appeared in the registry")
	}
	port := portOf(t, connected.BaseURL)

	before, err := f.store.Node(t.Context(), id)
	if err != nil {
		t.Fatalf("read node: %v", err)
	}

	// The store's timestamps have millisecond resolution, so the two writes have
	// to land in different milliseconds for the difference to be visible at all.
	// That is a property of the clock rather than of the rule being tested, so
	// it is waited for rather than hoped for.
	awaitTick(t, before.LastSeenAt)

	disconnect()

	if !f.awaitDisconnection(id) {
		t.Fatal("the node stayed in the registry after its socket closed")
	}

	// The enroller removes the registry entry before it records last seen, so
	// wait for the write.
	deadline := time.Now().Add(testTimeout)
	after, err := f.store.Node(t.Context(), id)
	for err == nil && after != nil && after.LastSeenAt <= before.LastSeenAt && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		after, err = f.store.Node(t.Context(), id)
	}
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if after == nil {
		t.Fatal("the node's record is gone after it disconnected")
	}
	if after.LastSeenAt <= before.LastSeenAt {
		t.Errorf("last seen went from %q to %q, want it to move",
			before.LastSeenAt, after.LastSeenAt)
	}

	// The port went with the tunnel; leaving it open would leave an address
	// that reaches nothing.
	if listening(t, port) {
		t.Errorf("port %d is still accepting connections", port)
	}
}

// A node that presents nothing gets a plain HTTP refusal, not a WebSocket that
// closes a moment later. It is the difference between a client that can report
// what happened and one that can only say the socket went away.
func TestAnEnrollmentWithoutASecretIsRefusedBeforeTheUpgrade(t *testing.T) {
	f := hub(t)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	_, res, err := websocket.Dial(ctx, f.url, nil) //nolint:bodyclose // closed below
	if err == nil {
		t.Fatal("the hub accepted a socket with no secret")
	}
	if res == nil {
		t.Fatalf("dial failed without a response: %v", err)
	}
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", res.StatusCode)
	}
	if got := res.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate %q, want %q", got, "Bearer")
	}
}

// A secret the hub never issued is refused with the code that tells the node to
// stop trying, because trying again cannot help.
func TestAnUnknownSecretIsRefusedTerminally(t *testing.T) {
	f := hub(t)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	node := &hublink.Link{
		Hub:            f.url,
		Target:         nodeAPI(t, http.NotFound),
		Token:          "enr_notatoken",
		CredentialPath: filepath.Join(t.TempDir(), "credentials.json"),
		Describe:       protocol.EnrollRequest{Name: "impostor"},
		Logger:         quiet(),
	}

	err := node.Run(ctx)
	if err == nil {
		t.Fatal("Run returned nil, want a refusal")
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("Run returned %v, want a refusal", err)
	}
}

// A node that opens a socket, presents a real token and then says nothing must
// not hold it forever. The deadline is short here so the test waits for the
// rule rather than for ten seconds of it.
func TestASilentNodeIsClosedOut(t *testing.T) {
	db := storetest.Open(t)

	issued, err := db.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)

	server := httptest.NewServer(&nodes.Enroller{
		Store:            db,
		Registry:         registry,
		HandshakeTimeout: 50 * time.Millisecond,
		Logger:           quiet(),
	})
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	header := http.Header{}
	header.Set("Authorization", "Bearer "+issued.Token)

	ws, res, err := websocket.Dial(ctx, //nolint:bodyclose // an upgraded dial leaves no body
		"ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		if res != nil {
			_ = res.Body.Close()
		}
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })

	_, _, err = ws.Read(ctx)
	if err == nil {
		t.Fatal("the hub kept a silent socket open")
	}
	if got := websocket.CloseStatus(err); got != 4408 {
		t.Errorf("close status %d, want 4408: %v", got, err)
	}

	// The token was never spent, so the operator can still use it.
	tokens, err := db.ListEnrollmentTokens(t.Context())
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	if len(tokens) != 1 || tokens[0].Uses != 0 {
		t.Errorf("tokens are %+v, want one unused", tokens)
	}
}

// A node that reconnects before the hub noticed the old socket was dead would
// otherwise leave a listener behind that nothing can reach.
func TestConnectingReplacesTheEarlierTunnel(t *testing.T) {
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)

	record := store.Node{ID: "nod_1", Name: "workstation"}

	first, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	registry.Connect(record, first, "first", "instance-first")

	second, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	registry.Connect(record, second, "second", "instance-second")

	connected, ok := registry.Get(record.ID)
	if !ok {
		t.Fatal("the node is not connected")
	}
	if portOf(t, connected.BaseURL) != second.Port() || connected.Token != "second" {
		t.Errorf("registry holds port %d token %q, want %d and %q",
			portOf(t, connected.BaseURL), connected.Token, second.Port(), "second")
	}
	if len(registry.List()) != 1 {
		t.Errorf("registry lists %d nodes, want 1", len(registry.List()))
	}

	// The replaced listener is closed, not merely dropped: an open port nothing
	// can reach is exactly the leak this rule exists to prevent.
	if listening(t, first.Port()) {
		t.Errorf("port %d is still open after being replaced", first.Port())
	}
}

// The socket that ends is not necessarily the current one. A dead socket
// reporting itself gone must not take down the tunnel a reconnection has
// already put in its place.
func TestADeadSocketDoesNotCloseTheTunnelThatReplacedIt(t *testing.T) {
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)

	record := store.Node{ID: "nod_1", Name: "workstation"}

	first, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	registry.Connect(record, first, "first", "instance-first")

	second, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	registry.Connect(record, second, "second", "instance-second")

	// The first socket only now notices it has gone.
	if registry.DisconnectTunnel(record.ID, first) {
		t.Error("the replaced tunnel reported itself current")
	}

	connected, ok := registry.Get(record.ID)
	if !ok {
		t.Fatal("the node lost its tunnel to a socket that was already dead")
	}
	if portOf(t, connected.BaseURL) != second.Port() {
		t.Errorf("registry holds port %d, want %d", portOf(t, connected.BaseURL), second.Port())
	}
	if !listening(t, second.Port()) {
		t.Errorf("port %d was closed by the socket it replaced", second.Port())
	}

	if !registry.DisconnectTunnel(record.ID, second) {
		t.Error("the current tunnel did not report itself current")
	}
	if _, ok := registry.Get(record.ID); ok {
		t.Error("the node stayed connected after its own socket ended")
	}
}

func TestDisconnectingAnUnknownNodeIsFine(t *testing.T) {
	registry := nodes.NewRegistry()
	registry.Disconnect("nod_nobody")

	if got := len(registry.List()); got != 0 {
		t.Errorf("registry lists %d nodes, want 0", got)
	}
}

// A node nobody has heard from for longer than the TTL is forgotten, along with
// its credential: a laptop that was enrolled once and thrown away should not
// still hold a key to the hub.
func TestTheReaperForgetsWhatHasNotBeenSeen(t *testing.T) {
	f := hub(t)
	var invalidated []string

	id, disconnect := f.link("workstation", f.token(), nodeAPI(t, http.NotFound), "t")
	if _, ok := f.awaitConnection(id); !ok {
		t.Fatal("the node never appeared in the registry")
	}
	disconnect()
	if !f.awaitDisconnection(id) {
		t.Fatal("the node stayed in the registry")
	}

	reaper := &nodes.Reaper{
		Store:    f.store,
		Registry: f.registry,
		TTL:      nodes.DefaultTTL,
		OnForget: func(_ context.Context, id string) { invalidated = append(invalidated, id) },
		// Long enough after enrollment that the node is past its TTL, said
		// rather than waited for.
		Now:    func() time.Time { return time.Now().Add(2 * nodes.DefaultTTL) },
		Logger: quiet(),
	}

	reaped, err := reaper.Once(t.Context())
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if len(reaped) != 1 || reaped[0] != id {
		t.Fatalf("reaped %v, want [%s]", reaped, id)
	}
	if len(invalidated) != 1 || invalidated[0] != id {
		t.Fatalf("ephemeral grants not invalidated: %v", invalidated)
	}

	record, err := f.store.Node(t.Context(), id)
	if err != nil {
		t.Fatalf("read node: %v", err)
	}
	if record != nil {
		t.Errorf("the node survived the reaper: %+v", *record)
	}
}

// A machine with work on it is not reaped, however long it has been gone.
//
// Forgetting a node takes its topics with it — their names, the projects they
// are about, and what the operator archived — and since topics moved to the hub
// there is nothing on the machine to restore them from: it enrols again as a
// new node with a new id. A laptop that has been in a drawer for a month is not
// a reason to throw away what somebody called their work.
func TestTheReaperSparesAMachineWithWorkOnIt(t *testing.T) {
	f := hub(t)

	id, disconnect := f.link("workstation", f.token(), nodeAPI(t, http.NotFound), "t")
	if _, ok := f.awaitConnection(id); !ok {
		t.Fatal("the node never appeared in the registry")
	}
	disconnect()
	if !f.awaitDisconnection(id) {
		t.Fatal("the node stayed in the registry")
	}

	if _, err := createTestTopic(t.Context(), f.store, store.Topic{
		ID: "tpc_1", NodeID: id, Name: "work on the machine in the drawer",
	}); err != nil {
		t.Fatalf("create topic: %v", err)
	}

	reaper := &nodes.Reaper{
		Store:    f.store,
		Registry: f.registry,
		TTL:      nodes.DefaultTTL,
		Now:      func() time.Time { return time.Now().Add(2 * nodes.DefaultTTL) },
		Logger:   quiet(),
	}

	reaped, err := reaper.Once(t.Context())
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if len(reaped) != 0 {
		t.Fatalf("reaped %v, want nothing: there is work on that machine", reaped)
	}

	topics, err := f.store.Topics(t.Context())
	if err != nil {
		t.Fatalf("read the topics: %v", err)
	}
	if len(topics) != 1 || topics[0].Name != "work on the machine in the drawer" {
		t.Fatalf("topics = %+v, want the work still there with its name", topics)
	}
}

// last_seen_at is written when a node connects, so a node that has held one
// socket open for two months has an old timestamp and a live tunnel. The tunnel
// is the truth.
func TestTheReaperSparesAConnectedNode(t *testing.T) {
	f := hub(t)

	id, _ := f.link("workstation", f.token(), nodeAPI(t, http.NotFound), "t")
	if _, ok := f.awaitConnection(id); !ok {
		t.Fatal("the node never appeared in the registry")
	}

	reaper := &nodes.Reaper{
		Store:    f.store,
		Registry: f.registry,
		TTL:      nodes.DefaultTTL,
		Now:      func() time.Time { return time.Now().Add(2 * nodes.DefaultTTL) },
		Logger:   quiet(),
	}

	reaped, err := reaper.Once(t.Context())
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if len(reaped) != 0 {
		t.Fatalf("reaped %v, want nothing", reaped)
	}

	if _, ok := f.registry.Get(id); !ok {
		t.Error("the connected node lost its tunnel")
	}
}

// awaitTick waits until the clock has moved past a timestamp the store wrote.
func awaitTick(t *testing.T, stamp string) {
	t.Helper()

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if time.Now().UTC().Format(storeTimeFormat) > stamp {
			return
		}
		time.Sleep(time.Millisecond)
	}

	t.Fatalf("the clock never moved past %q", stamp)
}

// storeTimeFormat is how the store writes a timestamp. It is here so a test can
// tell when the clock has moved far enough for the store to notice.
const storeTimeFormat = "2006-01-02T15:04:05.000Z07:00"

// listening reports whether anything answers on a local port.
func listening(t *testing.T, port int) bool {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = conn.Close()

	return true
}

// portOf is the port a base URL names, for the tests that are about which
// listener a node ended up on rather than about how it is reached.
func portOf(t *testing.T, base string) int {
	t.Helper()

	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse %q: %v", base, err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("port of %q: %v", base, err)
	}

	return port
}

// A hub that cannot write is a hub to try again, not one that stops the daemon.
//
// Taking a node's topics and opening its port happen on every connection, so a
// failure in either is not "this node is unwelcome" — it is one bad moment on
// the hub. Answering with the terminal code would stop a fleet of healthy
// daemons over a busy database.
//
// The token is the other half of it, and the half that made the first version
// of this wrong. Enrolling spends a use of it, so a failure *after* that left a
// node which never received its credential, dialling again with a token the hub
// now refuses — one hiccup and the operator had to issue another one. Nothing
// that can fail is left after the write, and this asserts the token is still
// good rather than only that the daemon kept trying.
func TestAHubThatCannotOpenAPortIsWorthAnotherTry(t *testing.T) {
	t.Parallel()

	f := hub(t)
	// The same shape as every port failure: the machine says no before anything
	// has been written down.
	f.broken.Store(true)

	token := f.token()
	stopped := f.dial(t, token)

	// It keeps trying rather than giving up. A terminal refusal comes back here
	// within the moment; this has to be waited out.
	select {
	case err := <-stopped:
		t.Fatalf("the daemon stopped over a port this hub could not open: %v", err)
	case <-time.After(2 * time.Second):
	}

	// And nothing was spent on the attempt: no node, no use of the token.
	nodes, err := f.store.ListNodes(t.Context())
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(nodes) != 0 {
		t.Errorf("nodes = %+v, want none: nothing got as far as being recorded", nodes)
	}

	issued, err := f.store.ListEnrollmentTokens(t.Context())
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	if len(issued) != 1 || issued[0].Uses != 0 {
		t.Fatalf("token = %+v, want its use unspent: the node never enrolled", issued)
	}

	// So when the hub is well again, the same token still works — which is the
	// whole point of not counting a failure against it.
	f.broken.Store(false)

	if _, ok := f.awaitAnyConnection(); !ok {
		t.Fatal("the node never enrolled once the hub could open a port")
	}
}

// A store that cannot be written is the same case, one step earlier.
func TestAHubThatCannotRecordTheNodeIsWorthAnotherTry(t *testing.T) {
	t.Parallel()

	f := hub(t)
	token := f.token()

	if err := f.store.Close(); err != nil {
		t.Fatalf("close the store: %v", err)
	}

	stopped := f.dial(t, token)

	select {
	case err := <-stopped:
		t.Fatalf("the daemon stopped over a hub that could not write: %v", err)
	case <-time.After(2 * time.Second):
	}
}

// dial runs a node against this hub and answers with where its Run ends up. The
// node is stopped when the test is.
func (f *fleet) dial(t *testing.T, token string) chan error {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)

	node := &hublink.Link{
		Hub:            f.url,
		Target:         nodeAPI(t, http.NotFound),
		Token:          token,
		CredentialPath: filepath.Join(t.TempDir(), "credentials.json"),
		Describe: protocol.EnrollRequest{
			InstanceID: "ins_test",
			Name:       "an upgraded node", Platform: "linux/amd64", Version: "test",
			Token: "ndt_test",
		},
		RetryDelay: 50 * time.Millisecond,
		RetryMax:   50 * time.Millisecond,
		Logger:     quiet(),
	}

	go func() { stopped <- node.Run(ctx) }()

	t.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			// Link.Run treats caller cancellation as a successful shutdown.
			if err != nil {
				t.Errorf("stop node link: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("the node never stopped")
		}
	})

	return stopped
}

// awaitAnyConnection waits for a node — any node — to appear in the registry.
func (f *fleet) awaitAnyConnection() (nodes.Connected, bool) {
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if live := f.registry.List(); len(live) > 0 {
			return live[0], true
		}
		time.Sleep(10 * time.Millisecond)
	}

	return nodes.Connected{}, false
}

// A machine the hub gave up on telling is not reaped either.
//
// Giving up leaves one thing: a line on the page saying a harness may still be
// running there on the operator's behalf. Reaping the node deletes the errand
// that line is drawn from, so the warning would disappear unread — and the
// machine, whose credential goes with the record, could never come back to be
// told. Dismissing it is what makes the node reapable, which puts a person
// rather than a timer in front of the one thing this hub cannot undo.
func TestTheReaperSparesAMachineItGaveUpOnTelling(t *testing.T) {
	f := hub(t)

	id, disconnect := f.link("workstation", f.token(), nodeAPI(t, http.NotFound), "t")
	if _, ok := f.awaitConnection(id); !ok {
		t.Fatal("the node never appeared in the registry")
	}
	disconnect()
	if !f.awaitDisconnection(id) {
		t.Fatal("the node stayed in the registry")
	}

	ctx := t.Context()
	if _, err := createTestTopic(ctx, f.store, store.Topic{ID: "tpc_1", NodeID: id}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	if _, err := f.store.ForgetTopic(ctx, "tpc_1", id); err != nil {
		t.Fatalf("forget topic: %v", err)
	}
	if err := f.store.AbandonForget(ctx, "tpc_1"); err != nil {
		t.Fatalf("abandon: %v", err)
	}

	reaper := &nodes.Reaper{
		Store:    f.store,
		Registry: f.registry,
		TTL:      nodes.DefaultTTL,
		Now:      func() time.Time { return time.Now().Add(2 * nodes.DefaultTTL) },
		Logger:   quiet(),
	}

	reaped, err := reaper.Once(ctx)
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if len(reaped) != 0 {
		t.Fatalf("reaped %v, want nothing: the operator has not seen the warning yet", reaped)
	}

	// Once they have, there is nothing left to say and the record can go.
	if _, err := f.store.AcknowledgeForgets(ctx, id); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}

	reaped, err = reaper.Once(ctx)
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if len(reaped) != 1 || reaped[0] != id {
		t.Fatalf("reaped %v, want [%s] once the warning was dismissed", reaped, id)
	}
}

// createTestTopic records a topic the way every topic is recorded — with its
// lifecycle and initial prepare operation — and answers the stored row.
func createTestTopic(ctx context.Context, s *store.Store, topic store.Topic) (store.Topic, error) {
	created, err := s.CreateTopicLifecycle(ctx, topic, store.NewID("opn"), store.ExecutionProfile{})
	if err != nil {
		return store.Topic{}, err
	}
	found, _, err := s.FindTopic(ctx, created.TopicID)
	return found, err
}
