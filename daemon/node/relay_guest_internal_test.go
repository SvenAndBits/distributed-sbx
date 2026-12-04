package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Only the VM boundary is scripted. Node resolution, HTTP proxying and TCP
// connections are real; the smoke suite covers runtime/guest reset itself.
type relayGuestManager struct {
	*scriptedGuest
	mu         sync.Mutex
	address    string
	attached   bool
	conns      chan *relayGuestConn
	targets    []*relayGuestTarget
	beforeDial func()
}

func (m *relayGuestManager) GuestRelay(topic string, generation uint64) (vm.RelayTarget, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.attached || topic != "tpc_guest" || generation != 1 {
		return nil, false
	}
	g := &relayGuestTarget{address: m.address, conns: m.conns, beforeDial: m.beforeDial}
	m.targets = append(m.targets, g)
	return g, true
}

func (m *relayGuestManager) stop(t *testing.T) {
	t.Helper()
	m.mu.Lock()
	m.attached = false
	targets := append([]*relayGuestTarget(nil), m.targets...)
	m.mu.Unlock()
	for _, g := range targets {
		if err := g.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

type relayGuestTarget struct {
	address     string
	mu          sync.Mutex
	closed      bool
	connections []*relayGuestConn
	conns       chan *relayGuestConn
	beforeDial  func()
}

func (g *relayGuestTarget) Confirm(ctx context.Context, port int) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return "", net.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, service, err := net.SplitHostPort(g.address)
	if err != nil {
		return "", err
	}
	if service != strconv.Itoa(port) {
		return "", errors.New("guest port not listening")
	}
	return g.address, nil
}

func (g *relayGuestTarget) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if g.beforeDial != nil {
		g.beforeDial()
	}
	_, service, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(service)
	if err != nil {
		return nil, err
	}
	if _, err := g.Confirm(ctx, port); err != nil {
		return nil, err
	}
	c, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	conn := &relayGuestConn{TCPConn: c.(*net.TCPConn), reading: make(chan struct{})}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, errors.Join(net.ErrClosed, conn.Abort())
	}
	g.connections = append(g.connections, conn)
	g.conns <- conn
	return conn, nil
}

func (g *relayGuestTarget) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil
	}
	g.closed = true
	var errs []error
	for _, c := range g.connections {
		errs = append(errs, c.Abort())
	}
	return errors.Join(errs...)
}

type relayGuestConn struct {
	*net.TCPConn
	reading  chan struct{}
	once     sync.Once
	aborts   atomic.Int32
	closed   sync.Once
	closeErr error
}

func (c *relayGuestConn) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.TCPConn.Read(p)
}

// Like the VM TCP wrapper, a graceful close and an abort share one release.
func (c *relayGuestConn) Close() error {
	c.closed.Do(func() { c.closeErr = c.TCPConn.Close() })
	return c.closeErr
}

func (c *relayGuestConn) Abort() error {
	c.closed.Do(func() {
		c.aborts.Add(1)
		c.closeErr = errors.Join(c.SetLinger(0), c.TCPConn.Close())
	})
	return c.closeErr
}

func relayGuestFixture(t *testing.T, address string) (*Node, *relayGuestManager, protocol.RelayTarget) {
	t.Helper()
	n, err := New(Config{ID: "nod_relay_guest", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	m := &relayGuestManager{scriptedGuest: &scriptedGuest{}, address: address, attached: true, conns: make(chan *relayGuestConn, 16)}
	n.UseSandbox(m, nil, nil, nil)
	n.prep["tpc_guest"] = &sandboxPrep{status: prepReady, generation: 1, cancel: func() {}}
	_, service, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(service)
	if err != nil {
		t.Fatal(err)
	}
	return n, m, protocol.RelayTarget{TopicID: "tpc_guest", Port: port, Scheme: "http", PublicHost: "relay.example"}
}

func TestRelayRequestCancellationAbortsGuestConnections(t *testing.T) {
	for _, stopVM := range []bool{false, true} {
		t.Run(strconv.FormatBool(stopVM), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			n, m, target := relayGuestFixture(t, listener.Addr().String())
			d, err := n.Resolve(ctx, target)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := d.DialContext(ctx, "tcp", "ignored:80")
			if err != nil {
				t.Fatal(err)
			}
			peer, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = peer.Close() }()
			if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			raw := <-m.conns
			if _, err := conn.Write([]byte("live")); err != nil {
				t.Fatal(err)
			}
			data := make([]byte, 4)
			if _, err := io.ReadFull(peer, data); err != nil || string(data) != "live" {
				t.Fatalf("precondition %q: %v", data, err)
			}
			result := make(chan error, 1)
			go func() { _, err := conn.Read(make([]byte, 1)); result <- err }()
			<-raw.reading
			if stopVM {
				m.stop(t)
			} else {
				cancel()
			}
			select {
			case err := <-result:
				if !errors.Is(err, net.ErrClosed) {
					t.Fatalf("read: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("guest read blocked")
			}
			if raw.aborts.Load() != 1 {
				t.Fatalf("Abort=%d", raw.aborts.Load())
			}
			if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
				t.Fatalf("peer not reset: %v", err)
			}
		})
	}
}

func TestRelayGuestStopAfterConnectionClose(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	n, m, target := relayGuestFixture(t, listener.Addr().String())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d, err := n.Resolve(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := d.DialContext(ctx, "tcp", "ignored:80")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()
	raw := <-m.conns
	// HTTP transport closes a completed request before VM teardown can run.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	m.stop(t)
	if got := raw.aborts.Load(); got != 0 {
		t.Fatalf("closed connection reset %d times", got)
	}
}

// RelayGuestHTTPRegression is called by the external test package so the real
// HTTP handler can exercise an internally prepared node without an import cycle.
func RelayGuestHTTPRegression(t *testing.T, handler func(*Node) http.Handler) {
	t.Helper()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "first") }))
	defer origin.Close()
	address := origin.Listener.Addr().String()
	n, m, target := relayGuestFixture(t, address)
	srv := httptest.NewServer(handler(n))
	defer srv.Close()
	encoded, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	request := func(want int, body string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/relay/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer relay-test")
		req.Header.Set(protocol.RelayTargetHeader, string(encoded))
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want || (body != "" && string(data) != body) {
			t.Fatalf("response %d %q, want %d %q", resp.StatusCode, data, want, body)
		}
		if want == 503 && resp.Header.Get(protocol.RelayRefusalHeader) == "" {
			t.Fatal("missing refusal header")
		}
	}
	request(200, "first")
	m.stop(t)
	origin.Close()
	request(503, "")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan struct{})
	second := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stop-before-headers" {
			close(received)
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "second")
	}))
	if err := second.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	second.Listener = listener
	second.Start()
	defer second.Close()
	m.mu.Lock()
	m.attached = true
	m.mu.Unlock()
	request(200, "second")
	// Stop precisely after resolution and before the guest's connect check.
	m.mu.Lock()
	m.beforeDial = func() { m.stop(t) }
	m.mu.Unlock()
	request(503, "")
	// This stop happens after the application receives a complete HTTP request,
	// while ReverseProxy is blocked reading its response headers.
	m.mu.Lock()
	m.attached = true
	m.beforeDial = nil
	m.mu.Unlock()
	req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/relay/stop-before-headers", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer relay-test")
	req.Header.Set(protocol.RelayTargetHeader, string(encoded))
	type outcome struct {
		response *http.Response
		err      error
	}
	result := make(chan outcome, 1)
	go func() { response, err := srv.Client().Do(req); result <- outcome{response, err} }()
	select {
	case <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("application did not receive request")
	}
	m.stop(t)
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatal(got.err)
		}
		defer func() { _ = got.response.Body.Close() }()
		if got.response.StatusCode != 503 || got.response.Header.Get(protocol.RelayRefusalHeader) == "" {
			t.Fatalf("VM stopped before headers: %d %v", got.response.StatusCode, got.response.Header)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("VM stop left response headers blocked")
	}
}
