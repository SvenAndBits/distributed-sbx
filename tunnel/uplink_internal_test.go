package tunnel

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// These reach inside the mux, because what they are about is the bookkeeping
// rather than the behaviour: a stream that answered correctly and then stayed
// in the table forever looks perfect from outside and takes the machine down a
// goroutine at a time.

const patience = 5 * time.Second

// held is how many streams this node's side of the tunnel is still holding.
func held(up *Uplink) (int, uint32) {
	m := up.current.Load()
	if m == nil {
		return 0, 0
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.streams), m.mine
}

// connected stands up both ends and hands back the node's uplink and a client
// that dials through it.
func connected(t *testing.T, handler http.Handler) (*Uplink, *http.Transport, func()) {
	t.Helper()

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	listener, err := Listen(t.Context(), "", quiet)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	hub := &http.Server{Handler: handler, ReadHeaderTimeout: patience}
	go func() { _ = hub.Serve(listener.Streams()) }()

	socket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = listener.Serve(r.Context(), ws)
	}))

	ctx, cancel := context.WithCancel(t.Context())

	up := &Uplink{}
	client := &Client{
		Hub:    "ws" + strings.TrimPrefix(socket.URL, "http"),
		Target: "127.0.0.1:1",
		Uplink: up,
		Logger: quiet,
	}

	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(ctx) }()

	transport := &http.Transport{DialContext: up.DialContext}

	for deadline := time.Now().Add(patience); !up.Connected(); {
		if time.Now().After(deadline) {
			t.Fatal("the node never connected")
		}

		time.Sleep(time.Millisecond)
	}

	return up, transport, func() {
		transport.CloseIdleConnections()
		cancel()
		// Client.Run treats cancellation as a normal tunnel shutdown.
		if err := <-stopped; err != nil {
			t.Errorf("stop tunnel client: %v", err)
		}
		socket.Close()
		_ = listener.Close()
	}
}

// A stream whose caller went away first is still a stream the node has to stop
// holding.
//
// The node takes its streams out of its table when its read loop is told they
// are over, and the hub used to stay quiet about a stream the node had closed
// itself — so the node waited on a queue nothing would ever close, keeping a
// goroutine and an id for the life of the tunnel. Once per idle connection that
// times out, which on a long-lived tunnel is all of them.
func TestAStreamTheNodeClosesFirstIsLetGo(t *testing.T) {
	t.Parallel()

	up, transport, stop := connected(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "written down")
	}))
	defer stop()

	client := &http.Client{Transport: transport}

	for range 3 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://hub/", nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}

		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("ask the hub: %v", err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
	}

	// Keep-alive holds the stream open on purpose, so this is the node being
	// the side that ends it — exactly the case that used to leak.
	transport.CloseIdleConnections()

	open, mine := 0, uint32(0)
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); {
		if open, mine = held(up); open == 0 && mine == 0 {
			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatalf("the node is still holding %d stream(s), mine=%d, after closing them", open, mine)
}

// A tunnel that has gone refuses a dial rather than pretending.
//
// Handing back a pipe on a dead mux was worse than an error twice over: the
// request waited for its own deadline instead of failing at once, and the
// goroutine carrying it waited on a queue that teardown had already been past —
// which is what stopped `Serve` returning, and so stopped the node reconnecting.
func TestDiallingAToppledTunnelFailsAtOnce(t *testing.T) {
	t.Parallel()

	up, transport, stop := connected(t, http.NotFoundHandler())

	m := up.current.Load()
	if m == nil {
		t.Fatal("nothing was published to dial through")
	}

	// The state a dial used to race: refusing new streams, before the queues
	// that exist have been closed.
	m.stop()

	if _, err := m.dial(t.Context()); err == nil {
		t.Error("a tunnel that is going down handed out a stream anyway")
	}

	transport.CloseIdleConnections()
	stop()
}

// Nothing waits on this tunnel once it has stopped.
//
// A stream the node opens borrows the context of whoever dialled it, and an
// http.Transport detaches that from the request as soon as the connection is
// pooled — so it is never cancelled while the connection lives. That left a
// frame queued against a full send buffer with nothing to wake it: the
// goroutine holding this tunnel's last outstanding count never finished, and
// Serve waited on it for good. The same hang the ordering above fixes, reached
// by the other road.
func TestNothingWaitsOnATunnelThatHasStopped(t *testing.T) {
	t.Parallel()

	m := &mux{
		send:    make(chan Frame, 1),
		streams: map[uint32]*stream{},
		next:    nodeOrigin,
		gone:    make(chan struct{}),
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// The queue full and nobody draining it, which is where a tunnel is once
	// its writer has met a dead socket.
	m.send <- Frame{Stream: nodeOrigin, Kind: KindData}

	emitted := make(chan struct{})

	go func() {
		defer close(emitted)
		// context.Background(), deliberately: this is the context an
		// http.Transport leaves behind, and it will never be cancelled.
		m.emit(context.Background(), Frame{Stream: nodeOrigin, Kind: KindClose})
	}()

	select {
	case <-emitted:
		t.Fatal("the frame went into a full queue")
	case <-time.After(50 * time.Millisecond):
	}

	m.stop()

	select {
	case <-emitted:
	case <-time.After(patience):
		t.Fatal("a tunnel that has stopped still has a goroutine waiting to write to it")
	}
}

// WaitConnected is what the node's startup sandbox reap waits on before it is
// allowed to delete anything, so the two answers have to be exactly these: an
// uplink that has never reached a hub waits until its caller gives up, and one
// that has returns at once. A false "connected" here is a reap deleting an
// operator's VMs on a claim nobody made.
func TestWaitConnectedAnswersOnlyOnceThereHasBeenATunnel(t *testing.T) {
	t.Parallel()

	lonely := &Uplink{}
	brief, giveUp := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer giveUp()
	if err := lonely.WaitConnected(brief); err == nil {
		t.Fatal("an uplink that never reached a hub reported a tunnel")
	}

	up, transport, stop := connected(t, http.NotFoundHandler())
	defer stop()
	defer transport.CloseIdleConnections()

	waiting, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	if err := up.WaitConnected(waiting); err != nil {
		t.Fatalf("WaitConnected on a live tunnel: %v", err)
	}
}

// The transition is the case the node actually hits: the reap starts before
// the link has connected and has to be woken by the connection, not by its own
// deadline. A wait that only ever answered an uplink already holding a tunnel
// would pass the test above and hang here, and a reap that hangs is a reap
// that never runs.
func TestWaitConnectedWakesOnTheTunnelItWasWaitingFor(t *testing.T) {
	t.Parallel()

	up := &Uplink{}
	woken := make(chan error, 1)
	waiting, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	go func() { woken <- up.WaitConnected(waiting) }()

	// Nothing may answer while there is no tunnel. This is the half that makes
	// the wake below mean something.
	select {
	case err := <-woken:
		t.Fatalf("WaitConnected answered %v before there was a tunnel", err)
	case <-time.After(20 * time.Millisecond):
	}

	release := up.hold(&mux{})
	defer release()

	select {
	case err := <-woken:
		if err != nil {
			t.Fatalf("WaitConnected woke with %v, want the tunnel it was waiting for", err)
		}
	case <-time.After(patience):
		t.Fatal("a tunnel arrived and WaitConnected slept through it")
	}
}
