package tunnel_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// These tests run both halves of the tunnel in one process, over real sockets:
// a real node API, the real client, a real WebSocket and the real listener. The
// property worth proving is that an ordinary HTTP request to the local port
// comes back with exactly what the node's own port would have returned, and
// nothing short of the whole chain proves that.

// tunnelled stands up a node API at target and the tunnel that reaches it. The
// returned base URL addresses the node through the hub's local port.
func tunnelled(t *testing.T, target string) (string, *tunnel.Listener) {
	t.Helper()

	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	served := make(chan error, 1)
	peer := make(chan *websocket.Conn, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		peer <- ws
		served <- listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(server.Close)

	// Testing cancels t.Context before cleanup; this fixture owns cancellation
	// so the WebSocket close handshake can finish before the client stops.
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)

	client := &tunnel.Client{
		Hub:    "ws" + strings.TrimPrefix(server.URL, "http"),
		Target: target,
	}

	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(ctx) }()

	// Both ends are torn down before the test's other cleanups run, so a leaked
	// goroutine shows up as a hang here rather than as noise somewhere else.
	t.Cleanup(func() {
		// Complete the close handshake before cancellation: abruptly closing the
		// client with frames pending can reset the peer's TCP connection.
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
			// Close may consume the peer's close frame before Serve resumes its
			// read. The socket we closed then reports net.ErrClosed instead.
			if err != nil && !errors.Is(err, net.ErrClosed) {
				t.Errorf("stop tunnel listener: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("the listener never stopped serving")
		}
	})

	return fmt.Sprintf("http://127.0.0.1:%d", listener.Port()), listener
}

func TestListenerReportsLocallyClosedWebSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	listener, err := tunnel.Listen(ctx, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	peer := make(chan *websocket.Conn, 1)
	beginServing := make(chan struct{})
	served := make(chan error, 1)
	handlerDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		peer <- ws
		<-beginServing
		served <- listener.Serve(ctx, ws)
	}))
	t.Cleanup(server.Close)
	startServing := sync.OnceFunc(func() { close(beginServing) })
	t.Cleanup(startServing)
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		_, _, err := client.Read(ctx)
		read <- err
	}()
	t.Cleanup(func() {
		cancel()
		startServing()
		if err := client.CloseNow(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		<-readerDone
		<-handlerDone
	})
	select {
	case ws := <-peer:
		if err := ws.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Error(err)
		}
	case <-ctx.Done():
		t.Fatal("the tunnel socket never opened")
	}
	select {
	case err := <-read:
		if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			t.Errorf("client close handshake: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the client did not receive the close handshake")
	}
	// Start Serve only after the actual close handshake and local socket close.
	// Its uncanceled read deterministically reaches websocket.prepareRead's
	// net.ErrClosed path, rather than consuming a peer CloseError itself.
	startServing()
	select {
	case err := <-served:
		if ctx.Err() != nil {
			t.Fatalf("listener context ended before the closed socket was read: %v", ctx.Err())
		}
		if !errors.Is(err, net.ErrClosed) || websocket.CloseStatus(err) != -1 {
			t.Errorf("listener after local WebSocket close: %v, want wrapped net.ErrClosed", err)
		}
	case <-ctx.Done():
		t.Fatal("the listener did not finish reading the closed socket")
	}
}

func quiet() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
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

// get makes a request through the tunnel and returns the status and the body.
func get(t *testing.T, client *http.Client, base, path string) (int, string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("get %s: %v", path, err)
	}
	defer func() { _ = res.Body.Close() }()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	return res.StatusCode, string(body)
}

func TestAnHTTPRequestReachesTheNodeAndComesBack(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo", r.Header.Get("X-Ask"))
		_, _ = fmt.Fprintf(w, "you asked for %s", r.URL.Path)
	}))
	t.Cleanup(node.Close)

	base, _ := tunnelled(t, strings.TrimPrefix(node.URL, "http://"))

	status, body := get(t, ownClient(t), base, "/topics")
	if status != http.StatusOK {
		t.Errorf("status %d, want 200", status)
	}
	if want := "you asked for /topics"; body != want {
		t.Errorf("body %q, want %q", body, want)
	}
}

// A response whose length is only known when the connection ends is the shape
// every streaming endpoint on the node has. It arrives intact only if the close
// the node sends becomes a half-close on the hub's side, after everything that
// came before it has been written.
func TestAResponseThatEndsAtEndOfFileArrivesWhole(t *testing.T) {
	body := strings.Repeat("streamed\n", 4096)

	node := hijacking(t, func(conn net.Conn) {
		// HTTP/1.0 with no content length: the body ends where the connection
		// does, so a premature close would truncate it and a missing one would
		// hang the client.
		_, _ = fmt.Fprintf(conn, "HTTP/1.0 200 OK\r\nContent-Type: text/plain\r\n\r\n%s", body)
		_ = conn.Close()
	})

	base, _ := tunnelled(t, node)

	status, got := get(t, ownClient(t), base, "/stream")
	if status != http.StatusOK {
		t.Errorf("status %d, want 200", status)
	}
	if got != body {
		t.Errorf("got %d bytes, want %d", len(got), len(body))
	}
}

// The tunnel carries the node's whole API, and some of that API is a terminal
// snapshot. Bytes have to arrive in order and in full, across a payload far
// larger than one frame.
func TestALargeBodyArrivesInOrder(t *testing.T) {
	const size = 4 << 20

	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64*1024)
		for i := range chunk {
			chunk[i] = byte(i)
		}
		for written := 0; written < size; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	t.Cleanup(node.Close)

	base, _ := tunnelled(t, strings.TrimPrefix(node.URL, "http://"))

	_, got := get(t, ownClient(t), base, "/big")
	if len(got) != size {
		t.Fatalf("got %d bytes, want %d", len(got), size)
	}
	for i := range got {
		if want := byte(i % (64 * 1024)); got[i] != want {
			t.Fatalf("byte %d is %d, want %d", i, got[i], want)
		}
	}
}

// One tunnel carries every request the hub makes to a node, so the streams on
// it have to be independent.
func TestConcurrentRequestsShareOneTunnel(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, r.URL.Path)
	}))
	t.Cleanup(node.Close)

	base, _ := tunnelled(t, strings.TrimPrefix(node.URL, "http://"))

	const count = 16
	done := make(chan error, count)
	httpClient := ownClient(t)

	for i := range count {
		go func() {
			want := fmt.Sprintf("/session/%d", i)
			_, got := get(t, httpClient, base, want)
			if got != want {
				done <- fmt.Errorf("got %q, want %q", got, want)

				return
			}
			done <- nil
		}()
	}

	for range count {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// A stream lives exactly as long as its connection. Nothing reports the end
// synchronously — the local close travels to the node and its close travels
// back — so this waits for the count rather than asserting on it once.
func TestStreamsEndWithTheirConnections(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	t.Cleanup(node.Close)

	base, listener := tunnelled(t, strings.TrimPrefix(node.URL, "http://"))
	httpClient := ownClient(t)

	for range 4 {
		if _, got := get(t, httpClient, base, "/ping"); got != "ok" {
			t.Fatalf("got %q, want %q", got, "ok")
		}
	}

	httpClient.CloseIdleConnections()

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if listener.OpenStreams() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("%d streams are still open", listener.OpenStreams())
}

// The hub is the only side that opens streams: it is the side with a port to
// connect to. A node that opens one is speaking some other protocol, and
// guessing what it meant is worse than stopping.
func TestAStreamTheNodeOpensEndsTheTunnel(t *testing.T) {
	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	served := make(chan error, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		served <- listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })

	frame := tunnel.Append(nil, tunnel.Frame{Stream: 7, Kind: tunnel.KindOpen})
	if err := ws.Write(ctx, websocket.MessageBinary, frame); err != nil {
		t.Fatalf("write: %v", err)
	}

	select {
	case err := <-served:
		if err == nil || !strings.Contains(err.Error(), "opened stream 7") {
			t.Errorf("Serve returned %v, want an opened-stream failure", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("the listener accepted a stream the node opened")
	}
}

// Frames are binary. A text message means the peer is speaking some other
// protocol.
func TestATextMessageEndsTheListener(t *testing.T) {
	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	served := make(chan error, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		served <- listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })

	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"hello":true}`)); err != nil {
		t.Fatalf("write: %v", err)
	}

	select {
	case err := <-served:
		if err == nil || !strings.Contains(err.Error(), "text message") {
			t.Errorf("Serve returned %v, want a text-message failure", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("the listener accepted a text message")
	}
}

// flood is more than a stream's queue holds plus what loopback socket buffers
// take, so a local connection that reads nothing is certain to be dropped.
const flood = 32 << 20

// A local connection that stops reading costs its own stream: once the node has
// sent more than the stream's queue holds, the hub closes the local connection
// and tells the node the stream is closed. Closing it is what ends the write
// that is blocked on it; without that, the stream would hang open.
func TestALocalConnectionThatStopsReadingIsClosedAndReported(t *testing.T) {
	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })

	// The node's side reads the hub's frames concurrently with the flood below,
	// so the hub's writer is never held up by an unread socket.
	frames := make(chan tunnel.Frame, 16)
	go func() {
		defer close(frames)

		var decoder tunnel.Decoder
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			decoded, err := decoder.Push(data)
			if err != nil {
				return
			}
			for _, f := range decoded {
				select {
				case frames <- f:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	next := func(why string) tunnel.Frame {
		t.Helper()

		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatalf("the tunnel socket ended while waiting for %s", why)
			}

			return f
		case <-ctx.Done():
			t.Fatalf("no frame within %s while waiting for %s", testTimeout, why)

			return tunnel.Frame{}
		}
	}

	var dialer net.Dialer
	local, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", listener.Port()))
	if err != nil {
		t.Fatalf("dial the listener's port: %v", err)
	}
	t.Cleanup(func() { _ = local.Close() })

	open := next("the stream to open")
	if open.Kind != tunnel.KindOpen {
		t.Fatalf("got a %s frame on stream %d, want an open", open.Kind, open.Stream)
	}
	id := open.Stream

	chunk := make([]byte, 64*1024)
	for range flood / len(chunk) {
		frame := tunnel.Append(nil, tunnel.Frame{Stream: id, Kind: tunnel.KindData, Payload: chunk})
		if err := ws.Write(ctx, websocket.MessageBinary, frame); err != nil {
			t.Fatalf("send data: %v", err)
		}
	}

	// The local connection has read nothing yet, so the close can only come
	// from the hub closing that connection itself.
	for {
		f := next("the dropped stream's close")
		if f.Stream != id {
			t.Fatalf("got a %s frame on stream %d, want the close of %d", f.Kind, f.Stream, id)
		}
		if f.Kind == tunnel.KindClose {
			break
		}
	}

	// Whatever reached the socket buffers before the drop is read first; then
	// the connection has to end rather than wait for more.
	if err := local.SetReadDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	if _, err := io.Copy(io.Discard, local); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the dropped stream's local connection was still open after %s", testTimeout)
	}
}

// Forgetting a node closes its tunnel from outside the read loop, and the port
// has to go with it — otherwise the hub would keep handing out an address that
// reaches nothing.
func TestCloseEndsServeAndShutsThePort(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	t.Cleanup(node.Close)

	listener, err := tunnel.Listen(t.Context(), "", quiet())
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	served := make(chan error, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		served <- listener.Serve(r.Context(), ws)
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client := &tunnel.Client{
		Hub:    "ws" + strings.TrimPrefix(server.URL, "http"),
		Target: strings.TrimPrefix(node.URL, "http://"),
	}
	go func() { _ = client.Run(ctx) }()

	port := listener.Port()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	httpClient := ownClient(t)

	if _, got := get(t, httpClient, base, "/ping"); got != "ok" {
		t.Fatalf("got %q, want %q", got, "ok")
	}

	if err := listener.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	select {
	case err := <-served:
		// A close the hub asked for is not a failure.
		if err != nil {
			t.Errorf("Serve returned %v, want nil", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("Close did not end Serve")
	}

	if open := listener.OpenStreams(); open != 0 {
		t.Errorf("%d streams survived the close", open)
	}

	httpClient.CloseIdleConnections()

	if listening(t, port) {
		t.Error("the port is still accepting connections")
	}
}

// hijacking runs handle against the raw connection of every request, which is
// how a test says exactly what bytes the node put on the wire. It returns the
// address to point the tunnel at.
func hijacking(t *testing.T, handle func(net.Conn)) string {
	t.Helper()

	var config net.ListenConfig

	tcp, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = tcp.Close() })

	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}

			go func() {
				// The request has to be read off the wire before the answer
				// goes back, or the client's write blocks against a full buffer.
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					_ = conn.Close()

					return
				}
				handle(conn)
			}()
		}
	}()

	return tcp.Addr().String()
}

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
