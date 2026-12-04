package tunnel_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const testTimeout = 10 * time.Second

func TestServeReadyPublishesBeforeNotificationAndCancelsOnPeerClose(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	node := httptest.NewServer(http.NotFoundHandler())
	defer node.Close()
	up := &tunnel.Uplink{}
	changes, unsubscribe := up.SubscribeConnectionChanges()
	defer unsubscribe()

	listener, err := tunnel.Listen(ctx, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	hubAPI := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
		ReadHeaderTimeout: testTimeout,
	}
	go func() { _ = hubAPI.Serve(listener.Streams()) }()
	defer func() { _ = hubAPI.Close() }()
	peer := make(chan *websocket.Conn, 1)
	peerDone := make(chan struct{})
	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(peerDone)
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = ws.CloseNow() }()
		peer <- ws
		_ = listener.Serve(r.Context(), ws)
	}))
	defer socket.Close()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(socket.URL, "http"), nil) //nolint:bodyclose // A successful upgrade has no response body.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	type notification struct {
		ctx       context.Context
		published bool
	}
	ready := make(chan notification, 1)
	done := make(chan error, 1)
	go func() {
		done <- tunnel.ServeWithReady(ctx, ws, node.Listener.Addr().String(), quiet(), up, func(connectionCtx context.Context) {
			select {
			case ready <- notification{ctx: connectionCtx, published: up.Connected()}:
			default:
				t.Error("duplicate readiness notification")
			}
		})
	}()
	var connectionCtx context.Context
	select {
	case event := <-ready:
		connectionCtx = event.ctx
		if !event.published || connectionCtx.Err() != nil {
			t.Fatal("readiness preceded a live uplink publication")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// A separate consumer still receives the publication edge: Ready did not take it.
	select {
	case <-changes:
	default:
		t.Fatal("readiness consumed the uplink's publication notification")
	}
	transport := &http.Transport{DialContext: up.DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	request, err := http.NewRequestWithContext(connectionCtx, http.MethodPost, "http://hub/ready", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("published control connection answered %d", response.StatusCode)
	}
	select {
	case remote := <-peer:
		if err := remote.CloseNow(); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-connectionCtx.Done():
	case <-ctx.Done():
		t.Fatal("peer close did not cancel readiness context")
	}
	select {
	case err := <-done:
		// CloseNow ends the peer without a WebSocket close handshake.
		if !errors.Is(err, io.EOF) {
			t.Errorf("node tunnel after abrupt peer close: %v, want EOF", err)
		}
	case <-ctx.Done():
		t.Fatal("node tunnel did not stop after peer close")
	}
	select {
	case <-peerDone:
	case <-ctx.Done():
		t.Fatal("hub tunnel did not stop after peer close")
	}
	if ctx.Err() != nil || up.Connected() {
		t.Fatal("connection close canceled its parent or left its uplink published")
	}
	select {
	case <-ready:
		t.Fatal("one connection notified readiness more than once")
	default:
	}
}

// These tests run a real WebSocket, a real TCP service and the real client. The
// thing worth proving is that bytes arrive intact and in order across three
// hops, and nothing short of the real pieces proves that.

// hub is the other end of the tunnel: it hands out frames and collects the ones
// that come back, so a test can say exactly what the hub did.
type hub struct {
	t  *testing.T
	ws *websocket.Conn

	decoder tunnel.Decoder
	queue   []tunnel.Frame

	// stopped carries the client's return value once its tunnel ends.
	stopped chan error
}

// dialled starts a client against a stub hub, terminating streams at target.
func dialled(t *testing.T, target string) *hub {
	t.Helper()

	h := &hub{t: t, stopped: make(chan error, 1)}
	accepted := make(chan *websocket.Conn, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ws.SetReadLimit(tunnel.HeaderSize + tunnel.MaxPayload)
		accepted <- ws

		// The handler must not return while the socket is in use.
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	client := &tunnel.Client{
		Hub:    "ws" + strings.TrimPrefix(server.URL, "http"),
		Target: target,
	}

	go func() { h.stopped <- client.Run(ctx) }()

	select {
	case h.ws = <-accepted:
	case <-time.After(testTimeout):
		t.Fatal("the client never dialled the hub")
	}

	t.Cleanup(func() { _ = h.ws.CloseNow() })

	return h
}

func (h *hub) send(f tunnel.Frame) {
	h.t.Helper()

	if err := h.trySend(f); err != nil {
		h.t.Fatalf("send %s frame: %v", f.Kind, err)
	}
}

// trySend is send for a caller that is not the test's own goroutine, where
// failing the test on the spot is not allowed: FailNow only ends the goroutine
// that calls it, so a Fatalf from a sender would leave the test running and
// report whatever it timed out on instead of what actually went wrong.
func (h *hub) trySend(f tunnel.Frame) error {
	ctx, cancel := context.WithTimeout(h.t.Context(), testTimeout)
	defer cancel()

	//nolint:wrapcheck // the caller says what it was sending
	return h.ws.Write(ctx, websocket.MessageBinary, tunnel.Append(nil, f))
}

// recv returns the next frame the client sent.
func (h *hub) recv() tunnel.Frame {
	h.t.Helper()

	ctx, cancel := context.WithTimeout(h.t.Context(), testTimeout)
	defer cancel()

	for len(h.queue) == 0 {
		kind, data, err := h.ws.Read(ctx)
		if err != nil {
			h.t.Fatalf("read frame: %v", err)
		}
		if kind != websocket.MessageBinary {
			h.t.Fatalf("client sent a text message")
		}

		frames, err := h.decoder.Push(data)
		if err != nil {
			h.t.Fatalf("decode: %v", err)
		}
		h.queue = append(h.queue, frames...)
	}

	next := h.queue[0]
	h.queue = h.queue[1:]

	return next
}

// recvData reads frames for a stream until it has collected want bytes,
// treating anything else as a failure.
func (h *hub) recvData(stream uint32, want int) string {
	h.t.Helper()

	var got strings.Builder
	for got.Len() < want {
		f := h.recv()
		if f.Stream != stream || f.Kind != tunnel.KindData {
			h.t.Fatalf("got a %s frame on stream %d, want data on %d", f.Kind, f.Stream, stream)
		}
		got.Write(f.Payload)
	}

	return got.String()
}

// stop closes the tunnel and returns what the client made of it.
func (h *hub) stop() error {
	h.t.Helper()

	_ = h.ws.Close(websocket.StatusNormalClosure, "")

	select {
	case err := <-h.stopped:
		return err
	case <-time.After(testTimeout):
		h.t.Fatal("the client did not stop")
		return nil
	}
}

// echoServer is the dumb service on the node side: whatever a stream sends, it
// sends back.
func echoServer(t *testing.T) string {
	t.Helper()

	return serviceOn(t, func(conn net.Conn) {
		_, _ = io.Copy(conn, conn)
	})
}

// serviceOn runs handle for every connection and returns the address.
func serviceOn(t *testing.T, handle func(net.Conn)) string {
	t.Helper()

	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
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

			go func() {
				defer conn.Close() //nolint:errcheck // the handler owns the connection
				handle(conn)
			}()
		}
	}()

	return listener.Addr().String()
}

// nowhere is an address nothing is listening on: a port that was bound long
// enough to be sure it is free, then released.
func nowhere(t *testing.T) string {
	t.Helper()

	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := listener.Addr().String()

	if err := listener.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	return addr
}

func TestAStreamReachesTheServiceOnTheNode(t *testing.T) {
	h := dialled(t, echoServer(t))

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})
	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindData, Payload: []byte("hello node")})

	if got := h.recvData(1, len("hello node")); got != "hello node" {
		t.Errorf("echoed %q, want %q", got, "hello node")
	}

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindClose})

	if f := h.recv(); f.Kind != tunnel.KindClose || f.Stream != 1 {
		t.Errorf("after close got %s on stream %d, want close on 1", f.Kind, f.Stream)
	}
	if err := h.stop(); err != nil {
		t.Errorf("client returned %v, want nil", err)
	}
}

// Multiplexing is the whole reason the frames carry a stream id. Two
// conversations on one socket must not become one conversation.
func TestStreamsDoNotCross(t *testing.T) {
	h := dialled(t, echoServer(t))

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})
	h.send(tunnel.Frame{Stream: 2, Kind: tunnel.KindOpen})
	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindData, Payload: []byte("first")})
	h.send(tunnel.Frame{Stream: 2, Kind: tunnel.KindData, Payload: []byte("second")})

	// Frames from two streams interleave arbitrarily, so they are collected by
	// stream rather than in order.
	got := map[uint32]*strings.Builder{1: {}, 2: {}}
	for got[1].Len() < len("first") || got[2].Len() < len("second") {
		f := h.recv()
		if f.Kind != tunnel.KindData {
			t.Fatalf("got a %s frame on stream %d", f.Kind, f.Stream)
		}
		if _, ok := got[f.Stream]; !ok {
			t.Fatalf("frame for unknown stream %d", f.Stream)
		}
		got[f.Stream].Write(f.Payload)
	}

	if got[1].String() != "first" || got[2].String() != "second" {
		t.Errorf("streams = %q and %q, want %q and %q",
			got[1], got[2], "first", "second")
	}
}

// A big body must arrive whole and in order: it crosses the frame size, so it
// is the case where reassembly can silently reorder or truncate.
func TestALargeBodyArrivesIntact(t *testing.T) {
	h := dialled(t, echoServer(t))

	// Not a repeating byte: a payload that is the same everywhere cannot show
	// that the pieces came back in the right order.
	var body strings.Builder
	for i := range 200_000 {
		body.WriteByte(byte('a' + i%26))
	}
	want := body.String()

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})

	// Sent in chunks, because that is what a real transfer looks like.
	for start := 0; start < len(want); start += 8192 {
		end := min(start+8192, len(want))
		h.send(tunnel.Frame{
			Stream: 1, Kind: tunnel.KindData, Payload: []byte(want[start:end]),
		})
	}

	if got := h.recvData(1, len(want)); got != want {
		t.Errorf("echo differed from what was sent (%d bytes back, %d sent)", len(got), len(want))
	}
}

// The node's API is not always there — it may not have started, or the port may
// be wrong. The hub has to be told, or it waits forever on a connection that
// will never be answered.
func TestAStreamToNothingIsClosed(t *testing.T) {
	h := dialled(t, nowhere(t))

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})
	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindData, Payload: []byte("anyone there?")})

	if f := h.recv(); f.Kind != tunnel.KindClose || f.Stream != 1 {
		t.Errorf("got %s on stream %d, want close on 1", f.Kind, f.Stream)
	}
	if err := h.stop(); err != nil {
		t.Errorf("client returned %v, want nil", err)
	}
}

// When the local service hangs up — which is what an HTTP server does at the
// end of a response — the hub must learn that the stream is over.
func TestTheServiceHangingUpClosesTheStream(t *testing.T) {
	target := serviceOn(t, func(conn net.Conn) {
		_, _ = conn.Write([]byte("bye"))
	})

	h := dialled(t, target)
	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})

	if got := h.recvData(1, len("bye")); got != "bye" {
		t.Errorf("got %q, want %q", got, "bye")
	}
	if f := h.recv(); f.Kind != tunnel.KindClose || f.Stream != 1 {
		t.Errorf("got %s on stream %d, want close on 1", f.Kind, f.Stream)
	}
}

// Being behind is not the same as being stuck, and only one of them is worth a
// dropped stream.
//
// A consumer that reads steadily but slower than the socket delivers will let
// its queue fill: a machine under load deschedules the goroutine draining it for
// a few milliseconds and the bytes pile up. That is every large transfer on a
// busy machine, and it used to cost the stream — the queue's bound was reached,
// the stream was dropped mid-body, and what the caller saw was a truncated
// response with no error to explain it.
//
// The body here is several times the bound, delivered faster than it is drained,
// so the queue is over its limit for most of the transfer. What must come back
// is all of it.
func TestAStreamThatIsMerelySlowIsNotDropped(t *testing.T) {
	// Reads in small sips with a pause between them: alive, making progress,
	// and far slower than the frames arrive.
	target := serviceOn(t, func(conn net.Conn) {
		buffer := make([]byte, 4096)
		for {
			n, err := conn.Read(buffer)
			if n > 0 {
				if _, err := conn.Write(buffer[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	})

	h := dialled(t, target)

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})

	var body strings.Builder
	for i := range 4 * 1024 * 1024 {
		body.WriteByte(byte('a' + i%26))
	}
	want := body.String()

	// Sent from a goroutine, because the drain writes the echo back as it goes
	// and nothing is reading it until below.
	sending := make(chan error, 1)
	go func() {
		defer close(sending)

		for start := 0; start < len(want); start += 32 * 1024 {
			end := min(start+32*1024, len(want))
			if err := h.trySend(tunnel.Frame{
				Stream: 1, Kind: tunnel.KindData, Payload: []byte(want[start:end]),
			}); err != nil {
				sending <- err

				return
			}
		}
	}()

	if got := h.recvData(1, len(want)); got != want {
		t.Errorf("a stream that was only slow lost bytes: %d back, %d sent", len(got), len(want))
	}

	if err := <-sending; err != nil {
		t.Errorf("sending the body: %v", err)
	}
}

// One socket carries every session on a node. A connection that stops reading —
// a wedged client, a process that stopped calling accept — must cost its own
// stream and nothing else: if it could stall the socket, one stuck request
// would freeze every terminal on the machine.
func TestAStreamThatStopsReadingDoesNotHoldUpTheOthers(t *testing.T) {
	// The first connection never reads. Every later one echoes, as usual.
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	var first sync.Once
	target := serviceOn(t, func(conn net.Conn) {
		deaf := false
		first.Do(func() { deaf = true })

		if deaf {
			<-release

			return
		}

		_, _ = io.Copy(conn, conn)
	})

	h := dialled(t, target)

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})

	// Enough to fill the local connection's buffers and then the stream's own,
	// which is the moment the tunnel has to choose between this stream and the
	// rest.
	chunk := make([]byte, 64*1024)
	for range flood / len(chunk) {
		h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindData, Payload: chunk})
	}

	h.send(tunnel.Frame{Stream: 2, Kind: tunnel.KindOpen})
	h.send(tunnel.Frame{Stream: 2, Kind: tunnel.KindData, Payload: []byte("still here")})

	// The echo says the tunnel is still working. The dropped stream's close,
	// which may arrive before or after it, says the node closed the local
	// connection instead of leaving the stream blocked on a write the service
	// never takes: the service holds its end open until the test ends, so the
	// close can only come from the node. recv bounds each wait.
	echoed, closed := false, false
	for !echoed || !closed {
		f := h.recv()
		switch {
		case f.Stream == 2 && f.Kind == tunnel.KindData:
			if got := string(f.Payload); got != "still here" {
				t.Fatalf("echoed %q, want %q", got, "still here")
			}
			echoed = true
		case f.Stream == 1 && f.Kind == tunnel.KindClose:
			closed = true
		case f.Stream != 1:
			t.Fatalf("got a %s frame on stream %d, want the echo on 2", f.Kind, f.Stream)
		}
	}
}

// A hub that reuses a live stream id would have two connections writing into
// one. There is no sane way to carry on, so the tunnel ends.
func TestReopeningALiveStreamEndsTheTunnel(t *testing.T) {
	h := dialled(t, echoServer(t))

	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})
	h.send(tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})

	select {
	case err := <-h.stopped:
		if err == nil || !strings.Contains(err.Error(), "reopened stream") {
			t.Errorf("client returned %v, want a reopened-stream failure", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("the client carried on after a duplicate open")
	}
}

// Frames are binary. A text message means the peer is speaking some other
// protocol, and guessing what it meant is worse than stopping.
func TestATextMessageEndsTheTunnel(t *testing.T) {
	h := dialled(t, echoServer(t))

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	if err := h.ws.Write(ctx, websocket.MessageText, []byte(`{"hello":true}`)); err != nil {
		t.Fatalf("write: %v", err)
	}

	select {
	case err := <-h.stopped:
		if err == nil || !strings.Contains(err.Error(), "text message") {
			t.Errorf("client returned %v, want a text-message failure", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("the client accepted a text message")
	}
}

// A hub that cannot be reached is an error the caller can act on, not something
// to retry silently inside Run.
func TestAnUnreachableHubIsReported(t *testing.T) {
	client := &tunnel.Client{Hub: "ws://" + nowhere(t), Target: "127.0.0.1:1"}

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	err := client.Run(ctx)
	if err == nil {
		t.Fatal("Run returned nil, want a dial failure")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run blocked until the deadline: %v", err)
	}
}
