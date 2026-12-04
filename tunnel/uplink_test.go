package tunnel_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// The tunnel carries requests both ways over the one socket the node dialled.
// These run both halves in one process over real sockets, for the reason the
// tests beside them do: the property worth proving is that an ordinary HTTP
// request made on either side arrives at the other's handler and comes back,
// and nothing short of the whole chain proves it.

// paired stands up both directions on one tunnel: an API on each side, and the
// way to reach the other's.
//
// nodeSide addresses the node's API through the hub's local port. hubSide is an
// http.Client the node uses to reach the hub, dialling through the tunnel — the
// host in its URLs is ignored, so the tests write one that says where it goes.
func paired(t *testing.T, nodeAPI, hubAPI http.Handler) (nodeSide string, hubSide *http.Client) {
	t.Helper()

	node := httptest.NewServer(nodeAPI)
	t.Cleanup(node.Close)

	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	// The hub's half: an ordinary http.Server, on the streams the node opens.
	// Nothing about it knows it is not on a port.
	hubDone := servePairedHub(t, listener.Streams(), hubAPI)

	served := make(chan error, 1)
	peer := make(chan *websocket.Conn, 1)

	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		peer <- ws
		served <- listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(socket.Close)

	// Testing cancels its context before cleanup; the fixture owns cancellation
	// so its peer can complete the WebSocket close handshake first.
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)

	up := &tunnel.Uplink{}
	client := &tunnel.Client{
		Hub:    "ws" + strings.TrimPrefix(socket.URL, "http"),
		Target: node.Listener.Addr().String(),
		Uplink: up,
	}

	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(ctx) }()

	transport := &http.Transport{DialContext: up.DialContext}

	t.Cleanup(func() {
		// The fixture must own shutdown rather than inheriting testing's
		// cancellation, which happens before any cleanup callback can run.
		if err := ctx.Err(); err != nil {
			t.Errorf("client context ended before fixture-owned close: %v", err)
		}
		// End and join the tunnel before closing idle HTTP connections, so tunnel
		// teardown itself must retire the pooled streams rather than relying on
		// the transport to drain them. Close normally before canceling the client.
		select {
		case ws := <-peer:
			if err := ws.Close(websocket.StatusNormalClosure, ""); err != nil {
				t.Errorf("close tunnel socket: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("the tunnel socket never opened")
		}
		cancel()

		select {
		case err := <-stopped:
			// Both a normal close handshake and caller cancellation return nil.
			if err != nil {
				t.Errorf("stop tunnel client: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("the client never stopped")
		}
		select {
		case err := <-served:
			// Our Close may consume the peer's close frame before Serve resumes
			// reading the locally closed socket. No other read error is expected.
			if err != nil && !errors.Is(err, net.ErrClosed) {
				t.Errorf("stop tunnel listener: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("the listener never stopped serving")
		}
		// The tunnel ending is what stops the hub's server, because the streams
		// it accepts stop coming. A hang here is that not happening.
		select {
		case <-hubDone:
		case <-time.After(testTimeout):
			t.Error("the hub kept serving after the tunnel ended")
		}
		transport.CloseIdleConnections()
	})

	// The uplink cannot dial until the socket is up, and Run returns nothing to
	// wait on. This is the connection arriving, not a pause hoping it has.
	waitFor(t, up.Connected, "the node never connected")

	return fmt.Sprintf("http://127.0.0.1:%d", listener.Port()), &http.Client{Transport: transport}
}

func servePairedHub(t *testing.T, inbound net.Listener, handler http.Handler) <-chan struct{} {
	t.Helper()
	hub := &http.Server{Handler: handler, ReadHeaderTimeout: testTimeout}
	done := make(chan struct{})
	t.Cleanup(func() {
		// This fallback runs after the fixture's natural-teardown assertion. It
		// also owns the hub when no WebSocket was admitted to close inbound.
		if err := hub.Close(); err != nil {
			t.Errorf("close paired hub: %v", err)
		}
		// Serve may not have registered its listener before cleanup begins.
		if err := inbound.Close(); err != nil {
			t.Errorf("close paired hub streams: %v", err)
		}
		<-done
	})
	go func() {
		defer close(done)
		// Natural tunnel teardown closes inbound; an explicit server close
		// instead returns http.ErrServerClosed. Serve always returns an error.
		if err := hub.Serve(inbound); !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve paired hub: %v", err)
		}
	}()
	return done
}

func TestPairedHubStopsWithoutWebSocketAdmission(t *testing.T) {
	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	inbound := listener.Streams()
	var hubDone <-chan struct{}
	t.Run("refused upgrade", func(t *testing.T) {
		t.Cleanup(func() {
			if err := listener.Close(); err != nil {
				t.Error(err)
			}
		})
		hubDone = servePairedHub(t, inbound, http.NotFoundHandler())
		refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(refused.Close)
		ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
		defer cancel()
		ws, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(refused.URL, "http"), nil)
		if err == nil {
			if closeErr := ws.CloseNow(); closeErr != nil {
				t.Error(closeErr)
			}
			t.Fatal("the refused WebSocket upgrade succeeded")
		}
		if response == nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("WebSocket refusal: response=%v, error=%v", response, err)
		}
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	})
	// Check the child cleanup before this parent rescue closes inbound, so a
	// missing fixture close-and-join fails without leaking the worker itself.
	t.Cleanup(func() {
		if err := inbound.Close(); err != nil {
			t.Error(err)
		}
		<-hubDone
	})
	select {
	case <-hubDone:
	default:
		t.Error("paired hub worker outlived cleanup after the WebSocket upgrade was refused")
	}
}

func TestPairedFixtureOwnsShutdownAfterTestContextEnds(t *testing.T) {
	// Register this cleanup first so both directions keep their pooled HTTP
	// connections until the fixture has joined the tunnel workers.
	nodeClient := ownClient(t)
	nodeSide, hub := paired(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, err := io.WriteString(w, "from the node"); err != nil {
				t.Error(err)
			}
		}),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, err := io.WriteString(w, "from the hub"); err != nil {
				t.Error(err)
			}
		}))
	t.Cleanup(func() {
		if !errors.Is(t.Context().Err(), context.Canceled) {
			t.Errorf("test context at cleanup: %v, want cancellation before fixture shutdown", t.Context().Err())
		}
	})
	if status, body := get(t, nodeClient, nodeSide, "/"); status != http.StatusOK || body != "from the node" {
		t.Fatalf("node response: %d %q", status, body)
	}
	if status, body := ask(t, hub, http.MethodGet, "http://hub/", ""); status != http.StatusOK || body != "from the hub" {
		t.Fatalf("hub response: %d %q", status, body)
	}
}

// waitFor blocks until done reports true, and fails with why if it never does.
func waitFor(t *testing.T, done func() bool, why string) {
	t.Helper()

	deadline := time.Now().Add(testTimeout)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal(why)
		}

		time.Sleep(time.Millisecond)
	}
}

// ask makes a request on the node's side of the tunnel and returns the status
// and body the hub answered with.
func ask(t *testing.T, client *http.Client, method, url, body string) (int, string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = res.Body.Close() }()

	answered, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	return res.StatusCode, string(answered)
}

func TestARequestTheNodeMakesReachesTheHubAndComesBack(t *testing.T) {
	t.Parallel()

	// Handed over on a channel rather than written to a variable: the handler
	// runs on the hub's goroutine and the assertion on the test's, and an HTTP
	// round trip between two goroutines is not a thing that orders their memory.
	asked := make(chan string, 1)

	_, hub := paired(t,
		http.NotFoundHandler(),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read what the node sent: %v", err)
			}
			asked <- r.Method + " " + r.URL.Path + " " + string(body)

			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, "written down")
		}))

	status, body := ask(t, hub, http.MethodPost, "http://hub/api/report", `{"state":"idle"}`)

	if status != http.StatusCreated {
		t.Errorf("status = %d, want %d", status, http.StatusCreated)
	}
	if body != "written down" {
		t.Errorf("body = %q, want %q", body, "written down")
	}
	select {
	case got := <-asked:
		if want := `POST /api/report {"state":"idle"}`; got != want {
			t.Errorf("the hub was asked %q, want %q", got, want)
		}
	default:
		t.Error("the hub's handler never ran")
	}
}

func TestBothDirectionsShareOneSocket(t *testing.T) {
	t.Parallel()

	nodeSide, hub := paired(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "from the node")
		}),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "from the hub")
		}))

	// Interleaved deliberately: the two sides allocate stream ids without
	// consulting each other, and a shared space would eventually put two
	// connections on one number and cross their bytes. Only the hub's allocator
	// actually walks here — keep-alive means the node reuses its one stream for
	// all eight rounds — so what this pins is that the hub walking past the
	// node's id does not disturb it.
	httpClient := ownClient(t)
	for i := range 8 {
		if status, body := get(t, httpClient, nodeSide, "/"); status != http.StatusOK || body != "from the node" {
			t.Fatalf("round %d asking the node: status %d, body %q", i, status, body)
		}

		status, body := ask(t, hub, http.MethodGet, "http://hub/", "")
		if status != http.StatusOK || body != "from the hub" {
			t.Fatalf("round %d asking the hub: status %d, body %q", i, status, body)
		}
	}
}

func TestAnUplinkWithNoTunnelSaysSo(t *testing.T) {
	t.Parallel()

	up := &tunnel.Uplink{}

	if up.Connected() {
		t.Error("an uplink that has never held a tunnel says it is connected")
	}

	_, err := up.DialContext(t.Context(), "tcp", "hub:80")
	if !errors.Is(err, tunnel.ErrNoTunnel) {
		t.Errorf("dial error = %v, want %v", err, tunnel.ErrNoTunnel)
	}
}

func TestTheTunnelSurvivesAStreamNobodyServes(t *testing.T) {
	t.Parallel()

	// A listener whose Streams nobody accepts. The node asking is the node
	// being ahead of the hub — a hub that dropped the tunnel over it would take
	// every terminal on the machine down with one report.
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "still here")
	}))
	t.Cleanup(node.Close)

	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	served := make(chan error, 1)

	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		served <- listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(socket.Close)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	up := &tunnel.Uplink{}
	client := &tunnel.Client{
		Hub:    "ws" + strings.TrimPrefix(socket.URL, "http"),
		Target: node.Listener.Addr().String(),
		Uplink: up,
	}

	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(ctx) }()

	t.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			// Client.Run normalizes cancellation to a successful shutdown.
			if err != nil {
				t.Errorf("stop tunnel client: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("the client never stopped")
		}
		select {
		case err := <-served:
			// Cancellation closes the client's socket without a close handshake;
			// a listener writer failure can instead cancel the read normally.
			// The kernel reports that close as a reset instead of an end of
			// stream when the client closed with data it had not read.
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("stop tunnel listener: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("the listener never stopped serving")
		}
	})

	waitFor(t, up.Connected, "the node never connected")

	// Closed rather than merely unaccepted: a stream nobody has got to yet is
	// waiting, which is what the queue is for, and waiting is not the state
	// under test. This is the hub that will never take one.
	_ = listener.Streams().Close()

	unserved := &http.Client{Transport: &http.Transport{DialContext: up.DialContext}}

	for range 4 {
		asked, done := context.WithTimeout(ctx, testTimeout)

		req, err := http.NewRequestWithContext(asked, http.MethodGet, "http://hub/", nil)
		if err != nil {
			done()
			t.Fatalf("request: %v", err)
		}

		res, err := unserved.Do(req) //nolint:bodyclose // there is no body on the path being tested
		if err == nil {
			_ = res.Body.Close()
			done()
			t.Fatal("a hub serving nothing answered a request anyway")
		}

		done()
	}

	base := fmt.Sprintf("http://127.0.0.1:%d", listener.Port())
	if status, body := get(t, ownClient(t), base, "/"); status != http.StatusOK || body != "still here" {
		t.Fatalf("the tunnel stopped carrying the hub's own requests: status %d, body %q",
			status, body)
	}
}

// A node whose tunnel drops keeps reconnecting while it is reporting.
//
// This is the shape `hublink` drives: Run, and when it returns, Run again, on
// one Uplink that outlives every socket underneath it. The requests run
// throughout rather than between the drops, because that is the whole failure —
// a dial that landed *while* a tunnel was being torn down used to leave `Serve`
// waiting on a goroutine that could never finish, so the node never learned its
// socket had gone and never dialled again. A request neatly before or after a
// drop never meets that window, which is why this hammers.
func TestANodeKeepsReconnectingWhileItReports(t *testing.T) {
	t.Parallel()

	var tunnels atomic.Int64

	dropping := make(chan *websocket.Conn, 16)

	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}

		listener, err := tunnel.Listen(r.Context(), "", quiet())
		if err != nil {
			return
		}
		defer func() { _ = listener.Close() }()

		hub := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "written down")
			}),
			ReadHeaderTimeout: testTimeout,
		}
		go func() { _ = hub.Serve(listener.Streams()) }()

		defer func() { _ = hub.Close() }()

		tunnels.Add(1)

		select {
		case dropping <- ws:
		default:
		}

		_ = listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(socket.Close)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	up := &tunnel.Uplink{}
	client := &tunnel.Client{
		Hub:    "ws" + strings.TrimPrefix(socket.URL, "http"),
		Target: "127.0.0.1:1",
		Uplink: up,
		Logger: quiet(),
	}

	// The supervisor, which is what hublink is: reconnect for as long as this
	// process wants a tunnel.
	var supervising sync.WaitGroup

	supervising.Add(1)

	go func() {
		defer supervising.Done()

		for ctx.Err() == nil {
			_ = client.Run(ctx)
		}
	}()

	// The reporters. Their failures are not assertions — a request made while
	// the socket is down is meant to fail — the point is that they are dialling
	// continuously, so that some of them land mid-teardown.
	transport := &http.Transport{DialContext: up.DialContext}
	t.Cleanup(transport.CloseIdleConnections)

	asking := &http.Client{Transport: transport, Timeout: time.Second}

	for range 4 {
		supervising.Add(1)

		go func() {
			defer supervising.Done()

			for ctx.Err() == nil {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://hub/", nil)
				if err != nil {
					return
				}

				if res, err := asking.Do(req); err == nil { //nolint:bodyclose // closed here
					_, _ = io.Copy(io.Discard, res.Body)
					_ = res.Body.Close()
				}
			}
		}()
	}

	// And the hub restarting under all of it.
	supervising.Add(1)

	go func() {
		defer supervising.Done()

		for ctx.Err() == nil {
			select {
			case ws := <-dropping:
				_ = ws.CloseNow()
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()

	// A node that has stopped reconnecting stops this counter dead. Six is far
	// more than the one drop it used to take, and far fewer than the hundreds a
	// working tunnel manages in the time allowed.
	want := int64(6)
	for deadline := time.Now().Add(testTimeout); tunnels.Load() < want; {
		if time.Now().After(deadline) {
			cancel()
			supervising.Wait()
			t.Fatalf("the node reconnected %d time(s), want at least %d: it stopped coming back",
				tunnels.Load(), want)
		}

		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	supervising.Wait()
}
