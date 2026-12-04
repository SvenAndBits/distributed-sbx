package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The hub API, tested against the real things it talks to: a real SQLite store,
// a real HTTP listener, real nodes that are ordinary HTTP servers on loopback,
// and a real GitHub that is a handful of handlers.
//
// A node here is not a stand-in for a node. It is what the hub actually reaches
// — an HTTP server on 127.0.0.1 that wants a bearer token — because the tunnel
// that gets it there is deliberately invisible at this layer.

const (
	appOrigin = "http://localhost:5173"
	password  = "1234-5678-9abc-def0-1234-5678"
)

// Only the immutable hash is shared: every hub still has its own operator and
// session. Compute it at production cost once, rather than for every API test.
var fixturePasswordHash = sync.OnceValues(func() (string, error) {
	return auth.HashPassword(password)
})

// fleet is the connected nodes, as the API reads them. It is the one seam this
// package has: standing up a real tunnel to test a proxy would be testing the
// tunnel.
type fleet struct {
	// Locked like the real registry is: a background drain reads the fleet
	// while a test connects a node mid-flight, which is a real sequence — a
	// machine coming back while the hub is delivering to the others.
	mu        sync.Mutex
	connected map[string]nodes.Connected
	dropped   []string
	// A one-shot observation of a guarded transition, for real SQLite contention
	// tests. Set and consumed under mu; it never replaces the transition itself.
	connectionApplyStarted chan struct{}
	// Observes the real guarded operation's cancellation channel without replacing
	// its SQLite transaction. Contention tests use it to coordinate cancellation.
	connectionApplyDone chan<- (<-chan struct{})
}

func (f *fleet) Get(id string) (nodes.Connected, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	node, ok := f.connected[id]

	return node, ok
}

func (f *fleet) List() []nodes.Connected {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := make([]nodes.Connected, 0, len(f.connected))
	for _, node := range f.connected {
		list = append(list, node)
	}

	return list
}

func (f *fleet) Disconnect(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped = append(f.dropped, id)
	delete(f.connected, id)
}

func (f *fleet) DisconnectConnection(node nodes.Connected) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.connected[node.Record.ID]
	if !ok || current.BaseURL != node.BaseURL {
		return false
	}
	f.dropped = append(f.dropped, node.Record.ID)
	delete(f.connected, node.Record.ID)
	return true
}

func (f *fleet) WithConnection(ctx context.Context, node nodes.Connected, apply func(context.Context) error) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.connected[node.Record.ID]
	if !ok || current.BaseURL != node.BaseURL || current.InstanceID != node.InstanceID {
		return false, nil
	}
	if f.connectionApplyStarted != nil {
		close(f.connectionApplyStarted)
		f.connectionApplyStarted = nil
	}
	if f.connectionApplyDone != nil {
		f.connectionApplyDone <- ctx.Done()
	}
	return true, apply(ctx)
}

func (f *fleet) put(id string, node nodes.Connected) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected[id] = node
}

func (f *fleet) droppedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.dropped)
}

type hub struct {
	t     *testing.T
	url   string
	store *store.Store
	fleet *fleet
	token string
	// when is what this hub calls the time, for the tests that need to be a
	// week later. Nil inside means now.
	when *atomic.Pointer[time.Time]
	// api is the hub itself, for the one test that stops it.
	api *api.API
	// said is everything this hub logged, for the tests that are about what a
	// failure recorded rather than about what it answered.
	said *sink
	// database is the database this hub is running on, for the tests that
	// assert on its rows or files or break it from outside.
	database storetest.Database
	// stop shuts this hub down early, for the test that starts another one on
	// the same database. It is also this hub's cleanup, so it runs once.
	stop func()
	// client sends this test's requests to the hub, on a transport of its own.
	client *http.Client
}

// reopen shuts this hub down and starts another on the same database, the
// way an operator's upgrade does: the production migrations run again over the
// store the previous hub left behind.
func (h *hub) reopen() *hub {
	h.t.Helper()
	h.stop()

	return newHubOn(h.t, h.database, "", "", "")
}

// sink is a log this test can read, written by a server whose requests are
// served on goroutines of their own.
type sink struct {
	mu      sync.Mutex
	written bytes.Buffer
}

func (s *sink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.written.Write(p)
}

func (s *sink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.written.String()
}

// clock moves this hub's idea of the time.
func (h *hub) clock(to time.Time) {
	h.when.Store(&to)
}

// ownClient is an HTTP client on a transport of its own. Closing any
// httptest.Server closes the idle connections of http.DefaultTransport, which
// breaks a request a parallel test is sending through it.
func ownClient(t *testing.T) *http.Client {
	t.Helper()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)

	return &http.Client{Transport: transport}
}

// newHub starts a hub with an operator who has already logged in.
func newHub(t *testing.T, github string) *hub {
	t.Helper()

	// No OAuth app, which is what most of these tests are about: a hub that
	// offers pasting a token and nothing else.
	return newHubWith(t, github, "", "")
}

// apiTestCipher is a column cipher under a fixed DEK, so the API tests exercise
// the real encryption path when they set and read the hub's secrets.
func apiTestCipher(t *testing.T) *crypt.Cipher {
	t.Helper()

	dek := make([]byte, crypt.DEKSize)
	for i := range dek {
		dek[i] = byte(i)
	}
	c, err := crypt.NewCipher(dek)
	if err != nil {
		t.Fatalf("build the test cipher: %v", err)
	}

	return c
}

// newHubWith is a hub told about both halves of a GitHub — the REST API and the
// host the OAuth endpoints are on — and which OAuth app to authorize as. An
// empty client id is a hub that does not offer the device flow.
func newHubWith(t *testing.T, github, githubWeb, clientID string) *hub {
	t.Helper()

	return newHubOn(t, storetest.New(t), github, githubWeb, clientID)
}

// newHubOn starts a hub on an existing database, which is how a test runs
// the production migrations over a store an earlier hub left behind.
//
// wrap is what stands in front of this hub's handler, for the one thing that
// does: the relay's host router, which main.go puts there.
func newHubOn(
	t *testing.T, d storetest.Database, github, githubWeb, clientID string,
	wrap ...func(*api.API, http.Handler) http.Handler,
) *hub {
	t.Helper()

	ctx := t.Context()
	// The API and Store share one clock so expiry tests move the whole Hub,
	// including persisted leases, rather than only handler timestamps.
	when := &atomic.Pointer[time.Time]{}
	now := func() time.Time {
		if said := when.Load(); said != nil {
			return *said
		}

		return time.Now()
	}
	db := d.Open(t, storetest.WithCipher(apiTestCipher(t)), storetest.WithClock(now))

	hashed, err := fixturePasswordHash()
	if err != nil {
		t.Fatalf("hash the password: %v", err)
	}
	if err := db.SetOperatorPassword(ctx, hashed); err != nil {
		t.Fatalf("set the password: %v", err)
	}

	config := auth.Config{Origins: []string{appOrigin}}
	way, err := auth.New(db, config)
	if err != nil {
		t.Fatalf("build the way in: %v", err)
	}

	connected := &fleet{connected: map[string]nodes.Connected{}}
	// A log of its own rather than the default one: what a hub writes when it
	// fails is a thing to assert on, and on `go test` output it is noise.
	said := &sink{}
	hubAPI := &api.API{
		Store: db, Nodes: connected, Auth: way,
		Logger:    slog.New(slog.NewTextHandler(said, nil)),
		GithubAPI: github, GithubWeb: githubWeb, GithubClientID: clientID,
		Now: now, Client: ownClient(t),
	}

	// Cleanups run in reverse: the server closes first, then the drains are
	// waited for, then the store this hub was lent is closed under nothing.
	t.Cleanup(hubAPI.Stop)

	var handler http.Handler
	handler = config.CORS(hubAPI.Handler())
	for _, front := range wrap {
		handler = front(hubAPI, handler)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	h := &hub{
		t: t, url: server.URL, client: server.Client(), store: db, fleet: connected,
		when: when, api: hubAPI, said: said, database: d,
	}
	h.stop = sync.OnceFunc(func() {
		server.Close()
		hubAPI.Stop()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(h.stop)
	// Creating a sandboxed topic pins it to a published image version and has
	// no fallback, so every fixture hub can reach a sandbox image repository.
	h.useSandboxImages(t, nil)
	h.token, err = db.CreateOperatorSession(ctx, auth.SessionLifetime)
	if err != nil {
		t.Fatalf("create the operator session: %v", err)
	}

	return h
}

func TestAnOperatorCanLogInThroughTheHub(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		new  func(*testing.T) *hub
	}{
		{"with DEK", func(t *testing.T) *hub { return newHub(t, "") }},
		{"without DEK", newHubWithoutDEK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.new(t)
			h.token = ""
			h.token = h.logIn()
			h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, nil)
		})
	}
}

func (h *hub) logIn() string {
	h.t.Helper()

	var session struct {
		Token string `json:"token"`
	}
	h.call(http.MethodPost, "/api/auth/password",
		map[string]string{"password": password}, http.StatusOK, &session)

	if session.Token == "" {
		h.t.Fatal("logging in returned no token")
	}

	return session.Token
}

// call makes an authenticated cross-origin request and insists on a status.
func (h *hub) call(method, path string, send any, want int, into any) {
	h.t.Helper()

	response := h.raw(method, path, send)
	defer func() { _ = response.Body.Close() }()

	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != want {
		h.t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.StatusCode, want, body)
	}

	if into != nil {
		if err := json.Unmarshal(body, into); err != nil {
			h.t.Fatalf("%s %s: unreadable answer %q: %v", method, path, body, err)
		}
	}
}

func (h *hub) raw(method, path string, send any) *http.Response {
	h.t.Helper()
	if method == http.MethodPost && path == "/api/topics" {
		if fields, ok := send.(map[string]any); ok {
			fields = maps.Clone(fields)
			if _, supplied := fields["requestId"]; !supplied {
				fields["requestId"] = store.NewID("req")
			}
			send = fields
		}
	}

	var body io.Reader
	if send != nil {
		encoded, err := json.Marshal(send)
		if err != nil {
			h.t.Fatalf("encode the request: %v", err)
		}
		body = bytes.NewReader(encoded)
	}

	request, err := http.NewRequestWithContext(h.t.Context(), method, h.url+path, body)
	if err != nil {
		h.t.Fatalf("build the request: %v", err)
	}

	request.Header.Set("Origin", appOrigin)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if h.token != "" {
		request.Header.Set("Authorization", "Bearer "+h.token)
	}

	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}

	return response
}

// node is what the hub reaches: an HTTP server on loopback that wants a token.
type node struct {
	record store.Node
	token  string
	server *httptest.Server

	// mu guards seen, which is every request that got past this node's own
	// bearer check — what the hub actually forwarded.
	//
	// A slice rather than a channel, and unbounded rather than buffered: one of
	// the assertions on it is a negative one, and a channel that drops when it
	// is full turns "the node was asked" into "the node was not asked" while a
	// channel that blocks wedges this handler and then the server's own
	// shutdown. Keeping everything is neither.
	mu   sync.Mutex
	seen []*http.Request
}

func (n *node) connected() nodes.Connected {
	return nodes.Connected{
		Record: n.record, BaseURL: n.server.URL, Token: n.token, InstanceID: "ins_" + n.record.ID,
	}
}

// asked is what the hub has sent this node so far.
func (n *node) asked() []*http.Request {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.seen)
}

// firstRequest waits for the hub to send this node something, and answers with
// the first thing it sent — the first ever, not the next one, which is what
// every caller wants because every caller makes exactly one request.
func (n *node) firstRequest(t *testing.T) *http.Request {
	t.Helper()

	var first *http.Request
	waitFor(t, "the hub to reach the node", func() bool {
		sent := n.asked()
		if len(sent) == 0 {
			return false
		}
		first = sent[0]

		return true
	})

	return first
}

// enroll writes a node into the store, the way one arrives: with a token.
//
// It is not connected by this — a node the hub knows of but cannot reach is a
// real and common state, and several tests want exactly it.
func (h *hub) enroll(name string) store.Node {
	h.t.Helper()

	ctx := h.t.Context()
	token, err := h.store.CreateEnrollmentToken(ctx, store.TokenGrant{})
	if err != nil {
		h.t.Fatalf("issue an enrollment token: %v", err)
	}

	enrolled, err := h.store.Enroll(ctx, token.Token, protocol.EnrollRequest{
		Name: name, Platform: "linux", Version: "test",
	})
	if err != nil {
		h.t.Fatalf("enroll %s: %v", name, err)
	}

	return enrolled.Node
}

// connect stands a node's API up on loopback and puts it in the fleet.
func (h *hub) connect(record store.Node, handler http.Handler) *node {
	h.t.Helper()

	n := &node{record: record, token: "ndt_" + record.ID}

	n.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+n.token {
			http.Error(w, "the node did not recognise that credential", http.StatusUnauthorized)

			return
		}

		// A copy, because the request is recycled once the handler returns and a
		// test reading it afterwards would read whatever came next.
		n.mu.Lock()
		n.seen = append(n.seen, r.Clone(context.WithoutCancel(r.Context())))
		n.mu.Unlock()

		handler.ServeHTTP(w, r)
	}))
	h.t.Cleanup(n.server.Close)

	h.fleet.put(record.ID, nodes.Connected{
		Record: record, BaseURL: n.server.URL, Token: n.token, InstanceID: "ins_" + record.ID,
	})

	return n
}

// online is a node that is both enrolled and reachable.
func (h *hub) online(name string, handler http.Handler) *node {
	h.t.Helper()

	return h.connect(h.enroll(name), handler)
}

// nothing is a node that answers every request with an empty list.
func nothing() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sandboxFileFixture(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	})
}

func TestTheNodeListSaysWhichOnesAreReachable(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.online("the connected one", nothing())
	h.enroll("the absent one")

	var listed []api.NodeView
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &listed)

	if len(listed) != 2 {
		t.Fatalf("listed %d nodes, want 2", len(listed))
	}

	for _, view := range listed {
		if view.Connected != (view.Name == "the connected one") {
			t.Fatalf("%s: connected = %v", view.Name, view.Connected)
		}
	}
}

// The whole point of asking rather than remembering: a machine that gains a
// checkout tool while it is running can check out, with no restart of anything
// and no re-enrollment.
func TestTheNodeListAsksEachMachineWhatItHasNow(t *testing.T) {
	t.Parallel()

	// What this node answers, which a test changes underneath the hub the way
	// somebody installing a tool would.
	has := make(chan protocol.Inventory, 1)
	has <- protocol.Inventory{
		Checkout:       protocol.CheckoutTool{Command: "gh repo clone", Present: false},
		GitLabCheckout: protocol.CheckoutTool{Command: "glab repo clone", Present: true},
	}

	h := newHub(t, "")
	h.online("the machine", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/inventory":
			answer := <-has
			has <- answer
			_ = json.NewEncoder(w).Encode(answer)
		case "/health":
			_ = json.NewEncoder(w).Encode(protocol.Health{
				ProjectDir: "/home/operator/projects", Writable: true,
			})
		default:
			t.Errorf("node list requested more than cheap inventory and health: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))

	var before []api.NodeView
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &before)
	if len(before) != 1 {
		t.Fatalf("nodes = %+v, want the one machine", before)
	}
	if before[0].CanCheckout {
		t.Error("canCheckout = true, want false: the machine says it has no gh")
	}
	if !before[0].CanCheckoutGitlab {
		t.Error("canCheckoutGitlab = false, want the current glab inventory presence")
	}
	if before[0].Health == nil || before[0].Health.ProjectDir != "/home/operator/projects" {
		t.Errorf("health = %+v, want what the machine answered", before[0].Health)
	}

	// Somebody installs gh. Nothing restarts, nothing re-enrolls, and the hub
	// is told nothing.
	<-has
	has <- protocol.Inventory{
		Checkout: protocol.CheckoutTool{Command: "gh repo clone", Present: true},
	}

	var after []api.NodeView
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &after)
	if !after[0].CanCheckout {
		t.Error("canCheckout = false, want true: gh arrived")
	}
	if after[0].CanCheckoutGitlab {
		t.Error("canCheckoutGitlab = true after glab was removed from current inventory")
	}

	// And what it said outlives the connection. The machine goes away; the list
	// still describes the machine as it last was, rather than as it enrolled —
	// which is the whole of what recording the answer is for.
	h.fleet.Disconnect(after[0].ID)

	var gone []api.NodeView
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &gone)
	if gone[0].Connected {
		t.Fatal("connected = true after the tunnel went")
	}
	if !gone[0].CanCheckout {
		t.Error("canCheckout = false after it went away, want what it last reported")
	}
	if gone[0].Health != nil {
		t.Errorf("health = %+v, want none: there is nobody to ask", gone[0].Health)
	}
}

// A node nobody can reach is listed, offline, with no live health.
func TestTheNodeListKeepsWhatAnUnreachableMachineLastSaid(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.enroll("the absent one")

	var listed []api.NodeView
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &listed)

	if len(listed) != 1 || listed[0].Connected {
		t.Fatalf("nodes = %+v, want the one offline machine", listed)
	}
	if listed[0].Health != nil {
		t.Errorf("health = %+v, want none: nothing answered", listed[0].Health)
	}
}

func TestForgettingANodeDropsItsTunnel(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	id := h.online("a node", nothing()).record.ID

	h.call(http.MethodDelete, "/api/nodes/"+id, nil, http.StatusNoContent, nil)

	if dropped := h.fleet.droppedIDs(); len(dropped) != 1 || dropped[0] != id {
		t.Fatalf("dropped %v, want [%s]", dropped, id)
	}

	var listed []api.NodeView
	h.call(http.MethodGet, "/api/nodes", nil, http.StatusOK, &listed)
	if len(listed) != 0 {
		t.Fatalf("still listed %d nodes", len(listed))
	}
}

func TestForgettingANodeThatWasNeverThere(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.call(http.MethodDelete, "/api/nodes/nod_nobody", nil, http.StatusNotFound, nil)
}

func TestAnEnrollmentTokenIsIssuedAndThenListedWithoutItsSecret(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	var issued store.IssuedToken
	h.call(http.MethodPost, "/api/enrollment-tokens",
		map[string]int{"uses": 3}, http.StatusCreated, &issued)

	if !strings.HasPrefix(issued.Token, "enr_") || issued.UsesAllowed != 3 {
		t.Fatalf("issued %+v", issued)
	}

	var listed []store.EnrollmentToken
	h.call(http.MethodGet, "/api/enrollment-tokens", nil, http.StatusOK, &listed)

	if len(listed) != 1 || listed[0].UsesAllowed != 3 || listed[0].Uses != 0 {
		t.Fatalf("listed %+v", listed)
	}

	encoded, err := json.Marshal(listed[0])
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if strings.Contains(string(encoded), issued.Token) {
		t.Fatalf("the token itself came back in the list: %s", encoded)
	}
}

func TestATokenTheHubWillNotMintIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.call(http.MethodPost, "/api/enrollment-tokens",
		map[string]int{"uses": 10_000}, http.StatusBadRequest, nil)
}

func TestAProjectNodeIsRememberedAndListed(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	h.call(http.MethodPut, "/api/project-nodes",
		map[string]any{"projectId": h.projectID(t, "Oldco/distributed"), "nodeId": "nod_1"}, http.StatusOK, nil)

	var listed []store.ProjectNode
	h.call(http.MethodGet, "/api/project-nodes", nil, http.StatusOK, &listed)

	if len(listed) != 1 || listed[0].Repo != "Oldco/distributed" || listed[0].NodeID != "nod_1" {
		t.Fatalf("listed %+v", listed)
	}
}

// The one thing about a project the operator owns, round-tripped.
func TestAProjectIconIsKeptAndThenUnset(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	const dot = "data:image/png;base64,iVBORw0KGgo="

	var stored store.ProjectIcon
	h.call(http.MethodPut, h.projectPath("/api/project-icons/", "Oldco/distributed"),
		map[string]string{"icon": dot}, http.StatusOK, &stored)
	if stored.Repo != "Oldco/distributed" || stored.Icon != dot {
		t.Fatalf("stored = %+v", stored)
	}

	var listed []store.ProjectIcon
	h.call(http.MethodGet, "/api/project-icons", nil, http.StatusOK, &listed)
	if len(listed) != 1 || listed[0].Icon != dot {
		t.Fatalf("listed = %+v", listed)
	}

	h.call(http.MethodDelete, h.projectPath("/api/project-icons/", "Oldco/distributed"), nil, http.StatusNoContent, nil)

	h.call(http.MethodGet, "/api/project-icons", nil, http.StatusOK, &listed)
	if len(listed) != 0 {
		t.Fatalf("listed = %+v, want none", listed)
	}
}

// An icon that is not one is refused before it is stored, because a stored
// icon that turns out not to be an image is a broken picture on a screen with
// no way to find out why.
func TestSomethingThatIsNotAnImageIsNotKeptAsOne(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	for _, icon := range []string{
		"",
		"not a data uri at all",
		"data:text/html;base64,PGgxPmhlbGxvPC9oMT4=",
		"data:image/png,not-base64-at-all",
		"data:image/png;base64,this is not base64",
		"<svg onload=alert(1)/>",
	} {
		h.call(http.MethodPut, h.projectPath("/api/project-icons/", "Oldco/distributed"),
			map[string]string{"icon": icon}, http.StatusBadRequest, nil)
	}
}

// A path that could never name a repository does not get a row of its own.
func TestAnIconForSomethingThatIsNotAProjectIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	h.call(http.MethodPut, "/api/project-icons/distributed",
		map[string]string{"icon": "data:image/png;base64,iVBORw0KGgo="}, http.StatusBadRequest, nil)
}

// The other thing about a project the operator owns, round-tripped. There is
// no body on either write: the repository in the path is the whole request.
func TestAProjectFavoriteIsKeptAndThenUnset(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	var stored store.ProjectFavorite
	h.call(http.MethodPut, h.projectPath("/api/project-favorites/", "Oldco/distributed"),
		nil, http.StatusOK, &stored)
	if stored.Repo != "Oldco/distributed" || stored.CreatedAt == "" {
		t.Fatalf("stored = %+v", stored)
	}

	// A second tab clicking the same star creates nothing and moves nothing:
	// the same answer, down to when the mark was made.
	var again store.ProjectFavorite
	h.call(http.MethodPut, h.projectPath("/api/project-favorites/", "Oldco/distributed"),
		nil, http.StatusOK, &again)
	if again != stored {
		t.Fatalf("second PUT = %+v, want %+v", again, stored)
	}

	var listed []store.ProjectFavorite
	h.call(http.MethodGet, "/api/project-favorites", nil, http.StatusOK, &listed)
	if len(listed) != 1 || listed[0].Repo != "Oldco/distributed" {
		t.Fatalf("listed = %+v", listed)
	}

	h.call(http.MethodDelete, h.projectPath("/api/project-favorites/", "Oldco/distributed"),
		nil, http.StatusNoContent, nil)

	h.call(http.MethodGet, "/api/project-favorites", nil, http.StatusOK, &listed)
	if len(listed) != 0 {
		t.Fatalf("listed = %+v, want none", listed)
	}
}

// A path that could never name a repository does not get a row of its own.
func TestAFavoriteForSomethingThatIsNotAProjectIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	h.call(http.MethodPut, "/api/project-favorites/distributed", nil, http.StatusBadRequest, nil)
	h.call(http.MethodDelete, "/api/project-favorites/distributed", nil, http.StatusBadRequest, nil)
}

func TestAProjectNodeWithHalfTheAnswerIsRefused(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.call(http.MethodPut, "/api/project-nodes",
		map[string]any{"projectId": h.projectID(t, "Oldco/distributed")}, http.StatusBadRequest, nil)
}

func TestATopicIsArchivedAndThenUnarchived(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("a filing cabinet").ID
	h.topicOn(node, "tpc_filed", "file this topic")
	viewPath := "/api/topic-views/" + node + "/tpc_filed"

	var archived store.TopicView
	h.call(http.MethodPut, viewPath,
		map[string]any{"archived": true}, http.StatusOK, &archived)

	if !archived.Archived {
		t.Fatalf("after archiving: %+v", archived)
	}

	// An absent field means "leave this alone", so an empty patch changes
	// nothing.
	var same store.TopicView
	h.call(http.MethodPut, viewPath,
		map[string]any{}, http.StatusOK, &same)

	if !same.Archived {
		t.Fatalf("after an empty patch: %+v", same)
	}

	var back store.TopicView
	h.call(http.MethodPut, viewPath,
		map[string]any{"archived": false}, http.StatusOK, &back)

	if back.Archived {
		t.Fatalf("after unarchiving: %+v", back)
	}
}

// Best-effort by ruling: the operator filing a topic away is not to be blocked
// by a machine that is off. The view is written whether or not the node is
// there.
func TestArchivingSucceedsWhileTheNodeIsAway(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("the absent one").ID
	h.topicOn(node, "top_away", "out of reach")

	var view store.TopicView
	h.call(http.MethodPut, "/api/topic-views/"+node+"/top_away",
		map[string]any{"archived": true}, http.StatusOK, &view)

	if !view.Archived {
		t.Fatalf("after archiving with the node away: %+v", view)
	}
}

func TestStoppingAndArchivingClearEachOther(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.enroll("a filing cabinet").ID
	h.topicOn(node, "top_1", "filed")

	var stopped store.TopicView
	h.call(http.MethodPut, "/api/topic-views/"+node+"/top_1",
		map[string]any{"stopped": true}, http.StatusOK, &stopped)

	if !stopped.Stopped || stopped.Archived {
		t.Fatalf("after stopping: %+v", stopped)
	}

	// "Stopped" and "put away" are one decision: archiving a stopped topic
	// takes it out of the stopped lane.
	var archived store.TopicView
	h.call(http.MethodPut, "/api/topic-views/"+node+"/top_1",
		map[string]any{"archived": true}, http.StatusOK, &archived)

	if !archived.Archived || archived.Stopped {
		t.Fatalf("after archiving: %+v", archived)
	}

	// And stopping it again takes it off the archive.
	var back store.TopicView
	h.call(http.MethodPut, "/api/topic-views/"+node+"/top_1",
		map[string]any{"stopped": true}, http.StatusOK, &back)

	if !back.Stopped || back.Archived {
		t.Fatalf("after stopping again: %+v", back)
	}
}

func TestAPathUnderApiThatIsNotAnEndpointSaysSo(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.call(http.MethodGet, "/api/nothing-like-this", nil, http.StatusNotFound, nil)
}

func TestEveryHubEndpointIsBehindTheGate(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.token = ""

	for _, path := range []string{
		"/api/hub", "/api/nodes", "/api/overview", "/api/github", "/api/repositories", "/api/projects",
		"/api/project-nodes", "/api/project-icons", "/api/project-favorites",
		"/api/enrollment-tokens",
		"/api/settings", "/api/settings/registries/dhi.io", "/api/project-credentials/1",
		"/api/topics/tpc_1/terminals",
		"/api/topics/tpc_1/operations/opn_1/output",
	} {
		response := h.raw(http.MethodGet, path, nil)
		_ = response.Body.Close()

		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET %s without a token: status %d", path, response.StatusCode)
		}
	}
}

// Forgetting a node cannot leave Hub-owned work filed under it.
func TestForgettingANodeLeavesNoWorkBehindIt(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node about to be forgotten", nothing())
	h.topicOn(node.record.ID, "top_unknown", "still here for now")
	if view := h.overview().Topics; len(view) != 1 {
		t.Fatalf("topics = %+v, want the topic listed while its node is enrolled", view)
	}

	if _, err := h.store.ForgetNode(t.Context(), node.record.ID); err != nil {
		t.Fatalf("forget node: %v", err)
	}

	if view := h.overview().Topics; len(view) != 0 {
		t.Fatalf("topics = %+v, want none: that machine is not this hub's any more", view)
	}

	stored, err := h.store.Topics(t.Context())
	if err != nil {
		t.Fatalf("read the topics: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("topics = %+v, want nothing filed under a node that is gone", stored)
	}
}
