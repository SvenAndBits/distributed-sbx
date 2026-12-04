package hublink_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// These tests run a real WebSocket server standing in for the hub, and a real
// TCP server standing in for the node's own API. Nothing is mocked: what is
// worth proving is that a socket, a handshake and a credential file survive
// contact with each other.

const wait = 5 * time.Second

var described = protocol.EnrollRequest{
	Name:     "beefy-vm",
	Platform: "linux/amd64",
	Version:  "0.1.0",
}

// connection is one node connection, as the hub saw it.
type connection struct {
	secret    string
	described protocol.EnrollRequest
}

// hub is the far end of the link: it answers the handshake and then does
// whatever the test told it to.
type hub struct {
	URL string

	mu       sync.Mutex
	accepted []connection

	// after runs once the handshake is answered. Returning ends the connection.
	// A nil after closes it immediately, which is what a hub restarting looks
	// like from here.
	after func(t *testing.T, ctx context.Context, ws *websocket.Conn, n int)

	// refuse, when set, closes the connection with that code instead of
	// answering.
	refuse websocket.StatusCode

	// refuses, when set, decides per secret. It is what "the hub was reset"
	// looks like from a node: the credential this machine holds means nothing
	// any more, and only a fresh token gets it back in.
	refuses func(secret string) websocket.StatusCode
}

func newHub(t *testing.T, h *hub) *hub {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if secret == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer ws.CloseNow() //nolint:errcheck // the test fails on what matters instead

		ctx := r.Context()
		kind, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		if kind != websocket.MessageText {
			t.Errorf("first message = %v, want text", kind)
			return
		}

		var request protocol.EnrollRequest
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Errorf("parse enrollment request: %v", err)
			return
		}

		n := h.record(connection{secret: secret, described: request})

		refuse := h.refuse
		if h.refuses != nil {
			refuse = h.refuses(secret)
		}
		if refuse != 0 {
			_ = ws.Close(refuse, "no")
			return
		}

		answer, err := json.Marshal(protocol.EnrollResponse{
			NodeID:     "nod_test",
			Credential: "ndc_issued",
		})
		if err != nil {
			t.Errorf("encode enrollment response: %v", err)
			return
		}
		if err := ws.Write(ctx, websocket.MessageText, answer); err != nil {
			return
		}

		if h.after != nil {
			h.after(t, ctx, ws, n)
		}
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}))
	t.Cleanup(server.Close)

	h.URL = server.URL

	return h
}

func (h *hub) record(c connection) int {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.accepted = append(h.accepted, c)

	return len(h.accepted) - 1
}

func (h *hub) connections() []connection {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]connection(nil), h.accepted...)
}

// awaitConnections waits for the hub to have seen n of them.
func (h *hub) awaitConnections(t *testing.T, n int) []connection {
	t.Helper()

	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if seen := h.connections(); len(seen) >= n {
			return seen
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("the hub saw %d connections, want %d", len(h.connections()), n)

	return nil
}

// guarded is a buffer two goroutines may touch: the link logs from its own, and
// the test reads while it is still running.
type guarded struct {
	mu      sync.Mutex
	written strings.Builder
}

func (g *guarded) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.written.Write(p) //nolint:wrapcheck // strings.Builder never returns one
}

func (g *guarded) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.written.String()
}

// awaitSecret waits for the hub to have been presented one. Which connection
// carries it is not worth asserting: a node retrying with a stale credential
// makes as many as the pause between attempts allows.
func (h *hub) awaitSecret(t *testing.T, secret string) {
	t.Helper()

	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		for _, seen := range h.connections() {
			if seen.secret == secret {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("the hub was never presented %q", secret)
}

// awaitCredentials waits for the node to have written the identity it was
// issued, and answers with it. was is whatever the test left in the file
// beforehand, and the empty string when it left nothing.
//
// Waiting on the connection is not the same thing and was the difference
// between a test that passed and one that passed on a machine with nothing else
// to do: the hub records a connection before it writes the enrollment response,
// so a test that cancelled as soon as one was recorded could stop the daemon
// before it had been told who it was, let alone written it down. The file is
// what these tests are about, so the file is what they wait for.
//
// What is waited for is a credential the test did not put there itself. A node
// replacing an identity it already holds writes over a file that already
// answers "there is a credential here", so waiting for one to be present is
// waiting for something that was true before the node started — and the answer
// is the old identity, on a machine slow enough to be asked before the new one
// lands.
func awaitCredentials(t *testing.T, path string, was string) hublink.Credentials {
	t.Helper()

	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		saved, err := hublink.LoadCredentials(path)
		if err == nil && saved.Credential != "" && saved.Credential != was {
			return saved
		}
		time.Sleep(5 * time.Millisecond)
	}

	t.Fatalf("the node never wrote a credential to %s", path)

	return hublink.Credentials{}
}

// link builds a Link against h, with its credential file in a fresh directory.
func link(t *testing.T, h *hub, token string) *hublink.Link {
	t.Helper()

	return &hublink.Link{
		Hub:            h.URL,
		Target:         "127.0.0.1:1",
		Token:          token,
		CredentialPath: filepath.Join(t.TempDir(), "credentials.json"),
		Describe:       described,
		RetryDelay:     time.Millisecond,
		RetryMax:       5 * time.Millisecond,
	}
}

// run starts a link and returns a function that stops it and reports what it
// returned.
func run(t *testing.T, l *hublink.Link) (context.CancelFunc, func() error) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()

	t.Cleanup(cancel)

	return cancel, func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(wait):
			t.Fatal("the link never stopped")
			return nil
		}
	}
}

func TestANodeEnrollsWithItsTokenAndComesBackWithItsCredential(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "enr_first")

	cancel, stopped := run(t, l)
	seen := h.awaitConnections(t, 2)
	cancel()

	if err := stopped(); err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}

	if seen[0].secret != "enr_first" {
		t.Errorf("first secret = %q, want the enrollment token", seen[0].secret)
	}
	// The token is spent by the first connection. A node that presented it
	// again would enroll as a second node, or not at all.
	if seen[1].secret != "ndc_issued" {
		t.Errorf("second secret = %q, want the issued credential", seen[1].secret)
	}
	if !reflect.DeepEqual(seen[0].described, described) {
		t.Errorf("description = %+v, want %+v", seen[0].described, described)
	}
	if !reflect.DeepEqual(seen[1].described, described) {
		t.Errorf("reconnect description = %+v, want startup snapshot %+v", seen[1].described, described)
	}
}

// The node has to be told what it is called, not just log it: the hub's id is
// the one the operator sees and the one every spawned agent is handed.
func TestTheNodeIsToldTheIdentityItWasIssued(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "enr_first")

	issued := make(chan string, 1)
	l.Enrolled = func(nodeID string) {
		select {
		case issued <- nodeID:
		default:
		}
	}

	cancel, stopped := run(t, l)
	h.awaitConnections(t, 1)

	select {
	case got := <-issued:
		if got != "nod_test" {
			t.Errorf("Enrolled(%q), want nod_test", got)
		}
	case <-time.After(wait):
		t.Fatal("the node was never told its identity")
	}

	cancel()
	_ = stopped()
}

func TestReadyNotifiesEveryReconnectAfterControlPublication(t *testing.T) {
	type connectionReady struct {
		ctx       context.Context
		published bool
	}
	ready := make(chan connectionReady, 1)
	sockets := make(chan *websocket.Conn, 1)
	reports := make(chan int, 1)
	h := newHub(t, &hub{
		after: func(t *testing.T, ctx context.Context, ws *websocket.Conn, number int) {
			listener, err := tunnel.Listen(ctx, "", slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = listener.Close() }()
			server := &http.Server{
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != "/notices" {
						t.Errorf("unexpected control request: %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					var notice protocol.Notice
					if err := json.NewDecoder(r.Body).Decode(&notice); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					select {
					case reports <- number:
						w.WriteHeader(http.StatusNoContent)
					case <-r.Context().Done():
					}
				}),
				ReadHeaderTimeout: wait,
			}
			serverDone := make(chan struct{})
			go func() {
				defer close(serverDone)
				_ = server.Serve(listener.Streams())
			}()
			defer func() {
				_ = server.Close()
				select {
				case <-serverDone:
				case <-time.After(wait):
					t.Error("control server did not stop")
				}
			}()
			select {
			case sockets <- ws:
			case <-ctx.Done():
				return
			}
			_ = listener.Serve(ctx, ws)
		},
	})
	up := &tunnel.Uplink{}
	l := link(t, h, "enr_first")
	l.Uplink = up
	l.Ready = func(connectionCtx context.Context) {
		// One notification per retained connection; the test consumes it before
		// ending that connection, so the callback never waits on the test worker.
		select {
		case ready <- connectionReady{ctx: connectionCtx, published: up.Connected()}:
		default:
			t.Error("duplicate readiness notification for a connection")
		}
	}
	control := hublink.NewControl(up)
	cancel, stopped := run(t, l)
	var previous context.Context
	for number := range 2 {
		var current connectionReady
		select {
		case current = <-ready:
		case <-time.After(wait):
			t.Fatalf("connection %d never notified readiness", number)
		}
		if !current.published || current.ctx.Err() != nil {
			t.Fatalf("connection %d notified before a live publication", number)
		}
		if previous != nil && previous.Err() == nil {
			t.Fatal("reconnection retained the old readiness context")
		}
		if err := control.ReportNotice(current.ctx, protocol.Notice{TopicID: "ready", Source: "test", Key: strconv.Itoa(number)}); err != nil {
			t.Fatalf("connection %d was not usable: %v", number, err)
		}
		select {
		case reportedOn := <-reports:
			if reportedOn != number {
				t.Fatalf("readiness %d used connection %d", number, reportedOn)
			}
		case <-time.After(wait):
			t.Fatal("control request never reached the hub")
		}
		select {
		case ws := <-sockets:
			if number == 0 {
				if err := ws.CloseNow(); err != nil {
					t.Fatal(err)
				}
			}
		case <-time.After(wait):
			t.Fatal("hub did not publish its connection")
		}
		previous = current.ctx
	}
	cancel()
	if err := stopped(); err != nil {
		t.Fatal(err)
	}
	if previous.Err() == nil {
		t.Fatal("stopping the link left its readiness context live")
	}
	if seen := h.connections(); len(seen) != 2 {
		t.Fatalf("readiness test established %d connections, want 2", len(seen))
	}
	select {
	case <-ready:
		t.Fatal("extra readiness notification after the link stopped")
	default:
	}
}

func TestTheCredentialOutlivesTheProcess(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "enr_first")

	cancel, stopped := run(t, l)
	saved := awaitCredentials(t, l.CredentialPath, "")
	cancel()
	_ = stopped()

	if saved.Credential != "ndc_issued" || saved.NodeID != "nod_test" || saved.Hub != h.URL {
		t.Errorf("saved = %+v, want the issued identity for %s", saved, h.URL)
	}

	// The credential is the node's identity, so it is nobody else's business.
	info, err := os.Stat(l.CredentialPath)
	if err != nil {
		t.Fatalf("stat credentials: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("credential mode = %v, want 0600", info.Mode().Perm())
	}

	// A daemon that restarts is a new Link over the same file, and it must be
	// the same node to the hub.
	next := link(t, h, "enr_first")
	next.CredentialPath = l.CredentialPath

	cancel, stopped = run(t, next)
	seen := h.awaitConnections(t, 2)
	cancel()
	_ = stopped()

	if seen[1].secret != "ndc_issued" {
		t.Errorf("secret after restart = %q, want the saved credential", seen[1].secret)
	}
}

// A node that cannot keep the credential it was just issued has spent its
// enrollment token for nothing. Trying again would only be refused, and the
// problem to show the operator is the unwritable state directory — which is
// what an unmounted volume looks like from inside a container.
func TestANodeThatCannotKeepItsCredentialStops(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "enr_first")
	l.CredentialPath = filepath.Join(t.TempDir(), "read-only", "credentials.json")

	if err := os.Mkdir(filepath.Dir(l.CredentialPath), 0o500); err != nil {
		t.Fatalf("make the directory unwritable: %v", err)
	}

	_, stopped := run(t, l)

	if err := stopped(); !errors.Is(err, hublink.ErrCredentialLost) {
		t.Fatalf("Run() = %v, want ErrCredentialLost", err)
	}
	if got := len(h.connections()); got != 1 {
		t.Errorf("the node connected %d times, want 1", got)
	}
}

// Credentials name the hub that issued them. Pointed somewhere else, a node has
// never been claimed and has only its enrollment token to offer.
func TestACredentialForAnotherHubIsNotPresented(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "enr_first")

	if err := hublink.SaveCredentials(l.CredentialPath, hublink.Credentials{
		Hub:        "http://somewhere.else",
		NodeID:     "nod_elsewhere",
		Credential: "ndc_elsewhere",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	cancel, stopped := run(t, l)
	seen := h.awaitConnections(t, 1)
	cancel()
	_ = stopped()

	if seen[0].secret != "enr_first" {
		t.Errorf("secret = %q, want the enrollment token", seen[0].secret)
	}
}

// A refused node cannot start working by trying again: its token is spent and
// the operator has to issue another. Retrying would only fill a log.
func TestARefusedNodeStops(t *testing.T) {
	h := newHub(t, &hub{refuse: 4401})
	l := link(t, h, "enr_spent")

	_, stopped := run(t, l)

	if err := stopped(); !errors.Is(err, hublink.ErrRefused) {
		t.Fatalf("Run() = %v, want ErrRefused", err)
	}
	if got := len(h.connections()); got != 1 {
		t.Errorf("the node connected %d times, want 1", got)
	}
}

// A daemon usually comes up before its machine has been enrolled: the service
// starts at boot and the operator enrols afterwards. So a node with nothing to
// present waits rather than stopping — and picks up the credential
// `distributed-node enroll` leaves beside it, without being restarted.
func TestANodeWithNothingToPresentWaitsToBeEnrolled(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "")

	cancel, stopped := run(t, l)

	if err := hublink.SaveCredentials(l.CredentialPath, hublink.Credentials{
		Hub:        h.URL,
		NodeID:     "nod_test",
		Credential: "ndc_issued",
	}); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	seen := h.awaitConnections(t, 1)
	cancel()
	_ = stopped()

	// The first connection the hub ever saw carried the credential, which is
	// also how this knows the waiting node dialled nothing while it had nothing
	// to present. Counting connections before saving the file would prove that
	// too, and would prove it at the instant the goroutine started — which is to
	// say it would prove nothing.
	if seen[0].secret != "ndc_issued" {
		t.Errorf("first secret = %q, want the credential the enrollment left", seen[0].secret)
	}
}

// The waiting is quiet. A node nobody has enrolled sits here until an operator
// acts, and a line every thirty seconds for however long that takes buries the
// log it is meant to be read from.
func TestAWaitingNodeSaysSoOnce(t *testing.T) {
	h := newHub(t, &hub{})
	l := link(t, h, "")

	// Under a lock, because the link writes to it from its own goroutine while
	// this one reads.
	said := &guarded{}
	l.Logger = slog.New(slog.NewTextHandler(said, nil))

	cancel, stopped := run(t, l)

	// Waited for, so that what follows is a node that has already said it once
	// rather than one that has not got there yet.
	deadline := time.Now().Add(wait)
	for !strings.Contains(said.String(), "waiting to be enrolled") {
		if time.Now().After(deadline) {
			t.Fatalf("the node never said it was waiting:\n%s", said.String())
		}
		time.Sleep(time.Millisecond)
	}

	// Then long enough for many more attempts at this link's own pacing — it
	// retries at most every RetryMax, and there is nothing else to watch for: a
	// node with nothing to present dials nothing, so the log is the only place
	// its second attempt could show up.
	time.Sleep(40 * l.RetryMax)
	cancel()
	_ = stopped()

	if got := strings.Count(said.String(), "waiting to be enrolled"); got != 1 {
		t.Errorf("said it %d times, want 1:\n%s", got, said.String())
	}
	if got := strings.Count(said.String(), "reconnecting to the hub"); got != 0 {
		t.Errorf("announced %d retries while waiting, want 0:\n%s", got, said.String())
	}
}

func TestAHubThatWillNotUpgradeStops(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	l := &hublink.Link{
		Hub:            server.URL,
		Target:         "127.0.0.1:1",
		Token:          "enr_spent",
		CredentialPath: filepath.Join(t.TempDir(), "credentials.json"),
		Describe:       described,
		RetryDelay:     time.Millisecond,
	}

	_, stopped := run(t, l)

	if err := stopped(); !errors.Is(err, hublink.ErrRefused) {
		t.Fatalf("Run() = %v, want ErrRefused", err)
	}
}

// The point of the handshake is what comes after it: the same socket becomes
// the tunnel, and the hub reaches the node's API through it.
func TestTheTunnelCarriesAStreamAfterEnrollment(t *testing.T) {
	service := echoServer(t)

	// Closed when the ping has come back. Waiting on the hub having *seen* a
	// connection is not enough: it is recorded before the handshake is even
	// answered, so cancelling on it tears the socket down underneath the
	// exchange this test exists to watch, and the read fails with EOF.
	echoed := make(chan struct{})

	h := newHub(t, &hub{
		after: func(t *testing.T, ctx context.Context, ws *websocket.Conn, n int) {
			t.Helper()

			// The node reconnects as soon as this returns, and the test is
			// finished by then. A second exchange would only be a race between
			// the frames and the shutdown.
			if n > 0 {
				<-ctx.Done()
				return
			}

			open := tunnel.Append(nil, tunnel.Frame{Stream: 1, Kind: tunnel.KindOpen})
			if err := ws.Write(ctx, websocket.MessageBinary, open); err != nil {
				t.Errorf("send open: %v", err)
				return
			}

			data := tunnel.Append(nil, tunnel.Frame{
				Stream: 1, Kind: tunnel.KindData, Payload: []byte("ping"),
			})
			if err := ws.Write(ctx, websocket.MessageBinary, data); err != nil {
				t.Errorf("send data: %v", err)
				return
			}

			var decoder tunnel.Decoder
			for {
				kind, raw, err := ws.Read(ctx)
				if err != nil {
					t.Errorf("read: %v", err)
					return
				}
				if kind != websocket.MessageBinary {
					t.Errorf("message kind = %v, want binary", kind)
					return
				}

				frames, err := decoder.Push(raw)
				if err != nil {
					t.Errorf("decode: %v", err)
					return
				}
				for _, f := range frames {
					if f.Kind != tunnel.KindData {
						continue
					}
					if string(f.Payload) != "ping" {
						t.Errorf("echoed %q, want %q", f.Payload, "ping")
					}
					close(echoed)

					return
				}
			}
		},
	})

	l := link(t, h, "enr_first")
	l.Target = service

	cancel, stopped := run(t, l)

	select {
	case <-echoed:
	case <-time.After(wait):
		t.Fatal("the ping never came back through the tunnel")
	}

	cancel()
	_ = stopped()
}

// echoServer stands in for the node's own API: it sends back what it is sent.
func echoServer(t *testing.T) string {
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
				defer conn.Close() //nolint:errcheck // the test asserts on what arrived
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()

	return listener.Addr().String()
}
