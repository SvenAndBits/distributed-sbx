package relay

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/coder/websocket"
)

type testFleet struct {
	mu   sync.Mutex
	node nodes.Connected
}

func (f *testFleet) Get(id string) (nodes.Connected, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.node, f.node.Record.ID == id
}

// This fixture's node is explicitly a protocol fake. It proves the hub boundary;
// the binary integration in e2e proves the real node and listener authorization.
func fixture(t *testing.T, handler http.Handler) (*Leases, *http.Client) {
	t.Helper()
	db := storetest.Open(t)
	grant, err := db.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := db.Enroll(t.Context(), grant.Token, protocol.EnrollRequest{Name: "relay test", Platform: "linux", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: enrolled.Node.ID}, "prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer node-secret" {
			t.Error("node hop lost credential")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(node.Close)
	// httptest's certificate covers example.com and *.example.com.
	m := &Leases{Config: Config{Host: "example.com:8443", Scheme: "https"}, Store: db, Nodes: &testFleet{node: nodes.Connected{Record: enrolled.Node, BaseURL: node.URL, Token: "node-secret", InstanceID: "instance"}}}
	server := httptest.NewTLSServer(m.Router(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(418) })))
	t.Cleanup(server.Close)
	t.Cleanup(func() { m.Close() })
	client := server.Client()
	transport := client.Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	client.Transport = transport
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client.Jar = jar
	client.Timeout = 5 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	t.Cleanup(transport.CloseIdleConnections)
	return m, client
}

func TestAdHocLeaseCannotTargetTheArmedGuestProxyPort(t *testing.T) {
	var calls atomic.Int32
	m, _ := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fakeNode(w, r) }))
	ctx := t.Context()
	host, _, err := m.Store.FindTopic(ctx, "topic")
	if err != nil {
		t.Fatal(err)
	}
	const topic = "tpc_0123456789abcdef"
	created, err := m.Store.CreateTopicLifecycle(ctx, store.Topic{ID: topic, NodeID: host.NodeID, Name: "sandbox", NameSource: store.NameDefault, Repo: "owner/repo", Dir: "/work/repo"}, "op_prepare", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Store.PinLifecycleCommand(ctx, protocol.LifecycleCommand{TopicID: topic, OperationID: created.Op.ID, Generation: 1, Kind: protocol.OperationPrepare, Relay: &protocol.RelayAuthority{Authority: "old.example:31000", Scheme: "https"}, RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}}}, []protocol.RelayLeaseDeclaration{{Key: "app", Subdomain: "app", Port: 3000}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Store.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: created.Op.ID, Generation: 1, Daemon: "instance", Seq: 1, Status: lifecycle.StatusSucceeded, RelayLeafExpiresAt: time.Now().Add(90 * 24 * time.Hour).Format(time.RFC3339Nano)}, "instance")
	if err != nil {
		t.Fatal(err)
	}
	if _, status, err := m.Open(ctx, topic, Request{Port: 31000}); err == nil || status != http.StatusConflict {
		t.Fatalf("public port: %d, %v", status, err)
	}
	if calls.Load() != 0 {
		t.Fatal("public-port request reached the node")
	}
	if _, status, err := m.Open(ctx, "topic", Request{Port: 31000}); err != nil || status != http.StatusCreated {
		t.Fatalf("host listener: %d, %v", status, err)
	}
}

func fakeNode(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/relay-probe" && r.Method == http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"scheme":"http"}`)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/ws") {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			kind, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), kind, data); err != nil {
				return
			}
		}
	}
	if strings.HasSuffix(r.URL.Path, "/stream") {
		_, _ = io.WriteString(w, "ready\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		<-r.Context().Done()
		return
	}
	w.Header().Add("Set-Cookie", "app=yes; Domain=example; HttpOnly; Path=/")
	w.Header().Add("Set-Cookie", cookieName+"=stolen; Secure; Path=/")
	w.Header().Add("Set-Cookie", hubCookieName+"=stolen; Secure; Path=/")
	_ = json.NewEncoder(w).Encode(struct {
		URI    string
		Header http.Header
	}{r.RequestURI, r.Header})
}

func open(t *testing.T, m *Leases, request Request) Result {
	t.Helper()
	result, status, err := m.Open(t.Context(), "topic", request)
	if err != nil || (status != 200 && status != 201) {
		t.Fatalf("open: %d %v", status, err)
	}
	return result
}

func fetch(t *testing.T, client *http.Client, address string, status int) *http.Response {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != status {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("%s: %d: %s", address, response.StatusCode, body)
	}
	if status >= 400 && status != http.StatusTeapot && response.Header.Get(protocol.RelayRefusalHeader) == "" {
		t.Fatalf("relay refusal has no header: %s (%d)", address, status)
	}
	return response
}

func TestRelayBootstrapAndIsolation(t *testing.T) {
	m, client := fixture(t, http.HandlerFunc(fakeNode))
	result := open(t, m, Request{Port: 1234})
	fetch(t, client, result.URL, 401)
	fetch(t, client, "https://unknown."+m.Config.Host+"/", 401)
	fetch(t, client, "https://example.com/", 418)
	w := httptest.NewRecorder()
	m.Router(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(418) })).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "https://two.labels."+m.Config.Host+"/", nil))
	if w.Code != http.StatusNotFound {
		t.Fatal("unrecognized multi-label relay host escaped into the hub mux")
	}
	if w.Header().Get(protocol.RelayRefusalHeader) == "" {
		t.Fatal("router 404 has no refusal header")
	}
	for _, to := range []string{"//evil.example", "https://evil.example", "/\\evil.example", "/%2fevil.example", "/%0d%0aLocation:evil"} {
		u, err := url.Parse(result.BootstrapURL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("to", to)
		u.RawQuery = q.Encode()
		fetch(t, client, u.String(), 400)
	}
	boot := fetch(t, client, result.BootstrapURL, 303)
	if boot.Header.Get("Referrer-Policy") != "no-referrer" || boot.Header.Get("Location") != "/" || boot.Header.Get("Cache-Control") != "no-store" {
		t.Fatal(boot.Header)
	}
	cookies := boot.Cookies()
	if len(cookies) != 1 || cookies[0].Name != cookieName || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Domain != "" || cookies[0].Path != "/" || strings.Contains(result.BootstrapURL, cookies[0].Value) {
		t.Fatalf("cookie: %+v", cookies)
	}
	fetch(t, client, result.BootstrapURL, 401)
	const path = "a%2Fb/%25//../c?q=%2F&x=1&x=2&bad=%zz"
	r, err := http.NewRequestWithContext(t.Context(), "GET", result.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer hub-secret")
	r.Header.Set("Proxy-Authorization", "Bearer proxy-secret")
	r.Header.Set("Cookie", "app=hello; "+hubCookieName+"=hub-secret")
	r.Header.Set("Forwarded", "for=evil")
	r.Header.Set("X-Forwarded-For", "evil")
	r.Header.Set("X-Forwarded-Foo", "evil")
	r.Header.Set("X-Real-IP", "evil")
	r.Header.Set(protocol.RelayTargetHeader, `{"topicId":"browser-controlled"}`)
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var got struct {
		URI    string
		Header http.Header
	}
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.URI != "/relay/"+path {
		t.Fatalf("URI %q", got.URI)
	}
	var target protocol.RelayTarget
	if err := json.Unmarshal([]byte(got.Header.Get(protocol.RelayTargetHeader)), &target); err != nil {
		t.Fatal(err)
	}
	if target != (protocol.RelayTarget{TopicID: "topic", Port: 1234, Scheme: "http", PublicHost: result.LeaseID + "." + m.Config.authority()}) {
		t.Fatalf("relay target: %+v", target)
	}
	if got.Header.Get("Authorization") != "Bearer node-secret" || strings.Contains(strings.Join(got.Header.Values("Cookie"), ";"), "distributed") || got.Header.Get("Proxy-Authorization") != "" {
		t.Fatal(got.Header)
	}
	if got.Header.Get("X-Forwarded-For") != "127.0.0.1" || got.Header.Get("X-Forwarded-Port") != "8443" || got.Header.Get("X-Forwarded-Host") != result.LeaseID+"."+m.Config.Host || got.Header.Get("X-Forwarded-Proto") != "https" || got.Header.Get("X-Forwarded-Foo") != "" || got.Header.Get("X-Real-IP") != "" {
		t.Fatal(got.Header)
	}
	if strings.Contains(got.Header.Get("Forwarded"), "evil") {
		t.Fatal(got.Header)
	}
	if got := response.Header.Values("Set-Cookie"); len(got) != 1 || got[0] != "app=yes; HttpOnly; Path=/" {
		t.Fatal(got)
	}
	other := open(t, m, Request{Port: 2345})
	fetch(t, client, other.URL, 401)
	u, _ := url.Parse(other.URL)
	client.Jar.SetCookies(u, cookies)
	fetch(t, client, other.URL, 401)
}

func TestRelayReuseReplacementAndExpiration(t *testing.T) {
	var probes atomic.Int32
	m, client := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/relay-probe" {
			probes.Add(1)
		} else {
			t.Errorf("unexpected node call: %s %s", r.Method, r.URL.Path)
		}
		fakeNode(w, r)
	}))
	asked := Request{Port: 1234}
	first := open(t, m, asked)
	reused := open(t, m, asked)
	if probes.Load() != 1 || m.leases[first.LeaseID].scheme != "http" {
		t.Fatal("lease reuse probed again or failed to store the scheme")
	}
	if first.LeaseID != reused.LeaseID || first.BootstrapURL == reused.BootstrapURL {
		t.Fatal("reuse did not issue a new ticket on the same lease")
	}
	fetch(t, client, first.BootstrapURL, 303)
	for _, changed := range []Request{{Port: 1234, Scheme: "http"}, {Port: 1234, Scheme: "http", RewriteHost: true}, {Port: 1234, Scheme: "https", RewriteHost: true}} {
		next := open(t, m, changed)
		if next.LeaseID == first.LeaseID {
			t.Fatal("mismatching reuse")
		}
		fetch(t, client, first.URL, 401)
		first = next
	}
	m.mu.Lock()
	m.tickets = map[string]ticket{"expired": {origin: first.LeaseID, expires: time.Now().Add(-time.Second)}}
	m.mu.Unlock()
	fetch(t, client, first.URL+"__distributed/bootstrap?t=expired&to=/", 401)
	m.sweep(time.Now().Add(idleLifetime))
	fetch(t, client, first.BootstrapURL, 401)
	first = open(t, m, asked)
	m.mu.Lock()
	m.leases[first.LeaseID].used = time.Now().Add(maxLifetime)
	m.mu.Unlock()
	m.sweep(time.Now().Add(maxLifetime))
	fetch(t, client, first.BootstrapURL, 401)
}

func TestRelayDeletionCancelsWebSocketAndStream(t *testing.T) {
	nodeHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/relay-probe" && !strings.HasPrefix(r.URL.Path, "/relay/") {
			t.Errorf("unexpected node control call: %s %s", r.Method, r.URL.Path)
		}
		fakeNode(w, r)
	})
	m, client := fixture(t, nodeHandler)
	for _, end := range []string{"delete", "replace", "instance", "shutdown", "idle"} {
		t.Run(end, func(t *testing.T) {
			result := open(t, m, Request{Port: 1234})
			fetch(t, client, result.BootstrapURL, 303)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			header := http.Header{"Origin": {m.Config.origin(result.LeaseID)}}
			wsURL := "wss" + strings.TrimPrefix(result.URL, "https") + "ws"
			c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.CloseNow() }()
			if err := c.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
				t.Fatal(err)
			}
			_, data, err := c.Read(ctx)
			if err != nil || string(data) != "hello" {
				t.Fatalf("echo %q %v", data, err)
			}
			header.Set("Origin", "https://evil.example")
			bad, response, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
			if bad != nil {
				_ = bad.CloseNow()
			}
			if response == nil || response.StatusCode != 403 || err == nil {
				t.Fatalf("foreign origin: %v %v", response, err)
			}
			_ = response.Body.Close()
			stream := fetch(t, client, result.URL+"stream", 200)
			buf := make([]byte, len("ready\n"))
			if _, err := io.ReadFull(stream.Body, buf); err != nil {
				t.Fatal(err)
			}
			switch end {
			case "delete":
				m.End(result.LeaseID, "", "")
			case "replace":
				open(t, m, Request{Port: 1234, RewriteHost: true})
			case "instance":
				node, _ := m.Nodes.Get(m.leases[result.LeaseID].node.Record.ID)
				node.InstanceID = "new"
				m.NodeConnected(node)
				fleet := m.Nodes.(*testFleet)
				fleet.mu.Lock()
				fleet.node = node
				fleet.mu.Unlock()
			case "shutdown":
				m.Close()
			case "idle":
				m.sweep(time.Now().Add(idleLifetime))
			}
			_, _, err = c.Read(ctx)
			if err == nil || ctx.Err() != nil {
				t.Fatalf("socket not actively cancelled: %v", err)
			}
			if _, err := io.ReadAll(stream.Body); err == nil {
				t.Fatal("stream did not end prematurely")
			}
			fetch(t, client, result.URL, 401)
		})
		// Shutdown is final; use a fresh manager for later cases.
		if end == "shutdown" {
			m, client = fixture(t, nodeHandler)
		}
	}
}

func TestRelayPendingCreationIsFenced(t *testing.T) {
	for _, end := range []string{"delete", "archive", "instance", "close"} {
		t.Run(end, func(t *testing.T) {
			entered, release := make(chan string, 1), make(chan struct{})
			m, _ := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/relay-probe" {
					var target protocol.RelayTarget
					if err := json.NewDecoder(r.Body).Decode(&target); err != nil {
						t.Error(err)
						return
					}
					entered <- strings.SplitN(target.PublicHost, ".", 2)[0]
					<-release
				}
				fakeNode(w, r)
			}))
			finished := make(chan error, 1)
			go func() { _, _, err := m.Open(t.Context(), "topic", Request{Port: 1234}); finished <- err }()
			var id string
			select {
			case id = <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("node never received relay probe")
			}
			switch end {
			case "delete":
				m.End(id, "", "")
			case "archive":
				node := m.leases[id].node
				yes := true
				if _, err := m.Store.SetTopicView(t.Context(), node.Record.ID, "topic", store.TopicViewPatch{Archived: &yes}); err != nil {
					t.Fatal(err)
				}
				m.End("", "topic", "")
			case "instance":
				node := m.leases[id].node
				node.InstanceID = "replacement"
				m.NodeConnected(node)
			case "close":
				m.Close()
			}
			close(release)
			select {
			case err := <-finished:
				if err == nil {
					t.Fatal("late probe published a lease")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("creation did not finish")
			}
			m.mu.Lock()
			count := len(m.leases)
			m.mu.Unlock()
			if count != 0 {
				t.Fatalf("%d leases survived", count)
			}
		})
	}
}

func TestRelayHostRefusalHeaders(t *testing.T) {
	m, _ := fixture(t, http.HandlerFunc(fakeNode))
	result := open(t, m, Request{Port: 1234})
	origin := m.Config.origin(result.LeaseID)
	for _, tc := range []struct {
		name, method, address string
		status                int
	}{
		{"authority", "GET", "https://" + result.LeaseID + ".example.com:9443/", 401},
		{"bootstrap-method", "POST", result.BootstrapURL, 405},
		{"bootstrap-path", "GET", origin + "/" + bootstrapPath + "?t=none&to=//elsewhere", 400},
		{"bootstrap-ticket", "GET", origin + "/" + bootstrapPath + "?t=none&to=/", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			m.Router(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), tc.method, tc.address, nil))
			if w.Code != tc.status || w.Header().Get(protocol.RelayRefusalHeader) != strings.TrimSpace(w.Body.String()) {
				t.Fatalf("refusal: %d %v %q", w.Code, w.Header(), w.Body.String())
			}
		})
	}
}

func TestRelayUpstreamRefusalHeaders(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(strconv.FormatBool(invalid), func(t *testing.T) {
			m, client := fixture(t, http.HandlerFunc(fakeNode))
			result := open(t, m, Request{Port: 1234})
			fetch(t, client, result.BootstrapURL, http.StatusSeeOther)
			stopped := httptest.NewServer(http.NotFoundHandler())
			stopped.Close()
			fleet := m.Nodes.(*testFleet)
			fleet.mu.Lock()
			fleet.node.BaseURL = stopped.URL
			if invalid {
				fleet.node.BaseURL = ":invalid"
			}
			fleet.mu.Unlock()
			response := fetch(t, client, result.URL, http.StatusBadGateway)
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.Header.Get(protocol.RelayRefusalHeader) != strings.TrimSpace(string(body)) {
				t.Fatalf("refusal differs from body: %v %q", response.Header, body)
			}
		})
	}
}

func TestRelayPassesNodeRefusalHeadersThrough(t *testing.T) {
	for _, refusal := range []string{"", "no topic listener"} {
		t.Run(refusal, func(t *testing.T) {
			m, client := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/relay-probe" {
					fakeNode(w, r)
					return
				}
				if refusal != "" {
					w.Header().Set(protocol.RelayRefusalHeader, refusal)
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			result := open(t, m, Request{Port: 1234})
			fetch(t, client, result.BootstrapURL, http.StatusSeeOther)
			r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, result.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != http.StatusNotFound || response.Header.Get(protocol.RelayRefusalHeader) != refusal {
				t.Fatalf("node response changed: %d %v", response.StatusCode, response.Header)
			}
		})
	}
}

func TestRelayConfig(t *testing.T) {
	for _, tc := range []struct {
		host, scheme, hub string
		valid             bool
	}{
		{"", "https", "", true},
		{"relay.example", "https", "https://hub.example", true},
		{"relay.example:8443", "https", "", true},
		{"proxy.localhost:29300", "http", "http://localhost:29300", true},
		{"relay.example", "http", "", false},
		{"relay.example", "ftp", "", false},
		{"relay.example", "https", "https://hub.relay.example", false},
		{"relay.example", "https", "https://relay.example", false},
		{"relay.example:0", "https", "", false},
		{"relay.example:", "https", "", false},
		{"user@relay.example", "https", "", false},
		{"relay.example/path", "https", "", false},
		{"relay.example?query", "https", "", false},
		{"127.0.0.1", "https", "", false},
		{"[::1]", "https", "", false},
		{".example", "https", "", false},
	} {
		if err := (Config{Host: tc.host, Scheme: tc.scheme}).Check(tc.hub, nil); (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	if err := (Config{Host: "relay.example", Scheme: "https"}).Check("", []string{"https://app.relay.example"}); err == nil {
		t.Fatal("allowed hub app in relay namespace")
	}
	for _, config := range []Config{{Host: "relay.example:443", Scheme: "https"}, {Host: "proxy.localhost:80", Scheme: "http"}} {
		if err := config.Check("", nil); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.TrimPrefix(config.origin("lease"), config.Scheme+"://"), ":") {
			t.Fatal("default port did not canonicalize")
		}
	}
}

func TestRelayTimerEndsExpiredAuthority(t *testing.T) {
	for _, deadline := range []string{"idle", "maximum"} {
		t.Run(deadline, func(t *testing.T) {
			m, client := fixture(t, http.HandlerFunc(fakeNode))
			result := open(t, m, Request{Port: 1234})
			m.mu.Lock()
			l := m.leases[result.LeaseID]
			if deadline == "idle" {
				l.used = time.Now().Add(-idleLifetime)
			} else {
				l.created = time.Now().Add(-maxLifetime)
			}
			// Move the clock state, then wake the real timer without sleeping.
			l.timer.Reset(0)
			m.mu.Unlock()
			select {
			case <-l.done:
			case <-time.After(5 * time.Second):
				t.Fatal("expiry timer did not invalidate the lease")
			}
			fetch(t, client, result.BootstrapURL, http.StatusUnauthorized)
		})
	}
}

func TestRelayRejectsSiblingOriginMutations(t *testing.T) {
	var reached atomic.Int32
	m, client := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/relay/") {
			reached.Add(1)
		}
		fakeNode(w, r)
	}))
	victim := open(t, m, Request{Port: 1234})
	sibling := open(t, m, Request{Port: 2345})
	fetch(t, client, victim.BootstrapURL, http.StatusSeeOther)
	origin := strings.TrimSuffix(victim.URL, "/")
	foreign := strings.TrimSuffix(sibling.URL, "/")
	for _, tc := range []struct {
		name, method string
		headers      http.Header
		status       int
	}{
		{"sibling-form", "POST", http.Header{"Origin": {foreign}, "Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}}, 403},
		{"sibling-put", "PUT", http.Header{"Origin": {foreign}}, 403},
		{"sibling-delete", "DELETE", http.Header{"Origin": {foreign}}, 403},
		{"sibling-patch", "PATCH", http.Header{"Origin": {foreign}}, 403},
		{"same-origin", "POST", http.Header{"Origin": {origin}}, 200},
		{"null-origin", "POST", http.Header{"Origin": {"null"}}, 403},
		{"duplicate-origin", "POST", http.Header{"Origin": {origin, foreign}}, 403},
		{"missing-origin-sibling", "POST", http.Header{"Sec-Fetch-Site": {"same-site"}}, 403},
		{"missing-origin-cross-site", "POST", http.Header{"Sec-Fetch-Site": {"cross-site"}}, 403},
		{"missing-origin-navigation", "POST", http.Header{"Sec-Fetch-Site": {"none"}, "Sec-Fetch-Mode": {"navigate"}}, 403},
		{"missing-origin-and-site", "POST", http.Header{"Sec-Fetch-Mode": {"cors"}}, 403},
		{"missing-origin-same-origin", "POST", http.Header{"Sec-Fetch-Site": {"same-origin"}}, 200},
		{"nonbrowser", "POST", http.Header{}, 200},
		{"safe-navigation", "GET", http.Header{"Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"navigate"}}, 200},
		{"socket-missing-origin-sibling", "GET", http.Header{"Upgrade": {"websocket"}, "Connection": {"Upgrade"}, "Sec-Fetch-Site": {"same-site"}}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reached.Load()
			r, err := http.NewRequestWithContext(t.Context(), tc.method, victim.URL, strings.NewReader("setting=changed"))
			if err != nil {
				t.Fatal(err)
			}
			r.Header = tc.headers
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response, err := client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != tc.status {
				t.Fatalf("status %d, want %d", response.StatusCode, tc.status)
			}
			if tc.status >= 400 && response.Header.Get(protocol.RelayRefusalHeader) == "" {
				t.Fatal("origin refusal has no refusal header")
			}
			want := before
			if tc.status == http.StatusOK {
				want++
			}
			if reached.Load() != want {
				t.Fatal("origin gate did not control target access")
			}
		})
	}
}

func TestRelayBoundsBootstrapTickets(t *testing.T) {
	m, client := fixture(t, http.HandlerFunc(fakeNode))
	first := open(t, m, Request{Port: 1234})
	other := open(t, m, Request{Port: 2345})
	for i := 1; i < maxLeaseTickets; i++ {
		open(t, m, Request{Port: 1234})
	}
	if _, status, err := m.Open(t.Context(), "topic", Request{Port: 1234}); err == nil || status != http.StatusTooManyRequests {
		t.Fatalf("ticket limit: %d %v", status, err)
	}
	m.mu.Lock()
	count := len(m.tickets)
	m.mu.Unlock()
	if count != maxLeaseTickets+1 {
		t.Fatalf("ticket count: %d", count)
	}
	// Neither the first issued ticket nor another lease's ticket was evicted.
	fetch(t, client, first.BootstrapURL, http.StatusSeeOther)
	fetch(t, client, other.BootstrapURL, http.StatusSeeOther)
	issued := open(t, m, Request{Port: 1234})
	u, err := url.Parse(issued.BootstrapURL)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	ticket := m.tickets[u.Query().Get("t")]
	ticket.expires = time.Now().Add(-time.Second)
	m.tickets[u.Query().Get("t")] = ticket
	m.mu.Unlock()
	open(t, m, Request{Port: 1234})
	m.mu.Lock()
	count = len(m.tickets)
	m.mu.Unlock()
	if count != maxLeaseTickets {
		t.Fatalf("expired ticket did not free its slot: %d", count)
	}
}

func TestRelayReusesAndBoundsBrowserGrants(t *testing.T) {
	m, client := fixture(t, http.HandlerFunc(fakeNode))
	first := open(t, m, Request{Port: 1234})
	boot := fetch(t, client, first.BootstrapURL, http.StatusSeeOther)
	key := boot.Cookies()[0].Value
	for range maxBrowserGrants + 1 {
		issued := open(t, m, Request{Port: 1234})
		boot := fetch(t, client, issued.BootstrapURL, http.StatusSeeOther)
		if boot.Cookies()[0].Value != key {
			t.Fatal("bootstrap replaced a valid browser grant")
		}
	}
	m.mu.Lock()
	count := len(m.grants[first.LeaseID].cookies)
	m.mu.Unlock()
	if count != 1 {
		t.Fatalf("same browser consumed %d grants", count)
	}
	// A client without a jar represents distinct new browsers on each bootstrap.
	newBrowser := *client
	newBrowser.Jar = nil
	for i := 1; i < maxBrowserGrants; i++ {
		issued := open(t, m, Request{Port: 1234})
		fetch(t, &newBrowser, issued.BootstrapURL, http.StatusSeeOther)
	}
	issued := open(t, m, Request{Port: 1234})
	fetch(t, &newBrowser, issued.BootstrapURL, http.StatusTooManyRequests)
	fetch(t, &newBrowser, issued.BootstrapURL, http.StatusUnauthorized)
	// Reuse still works at the limit and no previously authorized browser is lost.
	issued = open(t, m, Request{Port: 1234})
	boot = fetch(t, client, issued.BootstrapURL, http.StatusSeeOther)
	if boot.Cookies()[0].Value != key {
		t.Fatal("capacity pressure evicted the working browser")
	}
	fetch(t, client, first.URL, http.StatusOK)
	m.mu.Lock()
	count = len(m.grants[first.LeaseID].cookies)
	m.mu.Unlock()
	if count != maxBrowserGrants {
		t.Fatalf("grant count: %d", count)
	}
}
