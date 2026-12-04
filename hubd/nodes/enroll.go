package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// The hub's /enroll endpoint: the one socket a node ever opens.
//
// The exchange is short. The node presents a secret in the Authorization header
// of the upgrade and describes itself in one JSON message; the hub answers with
// the node's identity and its credential. After that the socket carries nothing
// but binary tunnel frames, and this file is out of the way.

// Path is where the enrollment socket lives.
const Path = "/enroll"

// DefaultHandshakeTimeout is how long a node has to describe itself before the
// hub gives up on it. A node that opens a socket and then says nothing would
// otherwise hold it for as long as the hub runs.
const DefaultHandshakeTimeout = 10 * time.Second

// Close codes. The 4000 range is the application's to define, and the node
// reads them: a refusal is final, where a dropped socket is worth retrying.
//
// The line between them is whose problem it is. A node that presents a spent
// token or a first message that is not an enrollment request is not going to do
// better by asking again; a hub that cannot write to its own database might,
// and the node is not the thing that is broken.
const (
	closeUnauthorized = websocket.StatusCode(4401)
	closeBadRequest   = websocket.StatusCode(4400)
	closeTimeout      = websocket.StatusCode(4408)
	// closeTryAgain is this hub failing rather than this node being unwelcome.
	// The node dials again after its backoff, which is the whole difference:
	// 4400 is terminal on the other end, and a hub that was briefly unable to
	// write would otherwise stop a daemon for good.
	closeTryAgain = websocket.StatusCode(4503)
)

// Enroller serves /enroll. It is an http.Handler, so it needs nothing from the
// server it is mounted on — unlike the hub it replaces, which had to reach past
// its framework to upgrade a connection at all.
type Enroller struct {
	Store    *store.Store
	Registry *Registry

	// Host is the interface a node's tunnel port binds to. Empty means
	// loopback, and it should stay that way unless something else on the
	// machine genuinely has to reach the node's API: the port carries the
	// node's API without the node's authentication in front of it.
	Host string

	// HandshakeTimeout bounds the exchange before the tunnel starts. Zero means
	// DefaultHandshakeTimeout.
	HandshakeTimeout time.Duration

	// Reports answers the requests a node makes of this hub, over the tunnel it
	// dialled. Nil means this hub does not take them, which costs a node a
	// refused stream per report and nothing else.
	//
	// It carries no credential and needs none. A stream on a node's tunnel came
	// from the node that opened that tunnel and cannot have come from anywhere
	// else, so the identity is the connection — which is why the handler is
	// given the node id here rather than reading one out of the request, where
	// a caller could put somebody else's.
	Reports func(Connected) http.Handler

	// OnDisconnect retires authority for this exact connection, even if a newer
	// same-instance tunnel replaced it. Nil when no connection-bound API is served.
	OnDisconnect func(Connected)

	// OnConnect installs the Hub's reconciliation barrier before the tunnel is
	// exposed. registered closes immediately after Registry.Connect. The
	// enroller does not wait on the returned channel; the signature matches
	// api.API.NodeConnected so hubd passes that method as it is, and its
	// channel closes once machine evidence has been applied. Nil in unit tests
	// that enroll without an API behind them.
	OnConnect func(node Connected, registered <-chan struct{}) <-chan struct{}

	Logger *slog.Logger
}

func (e *Enroller) handshakeTimeout() time.Duration {
	if e.HandshakeTimeout == 0 {
		return DefaultHandshakeTimeout
	}

	return e.HandshakeTimeout
}

func (e *Enroller) log() *slog.Logger {
	if e.Logger == nil {
		return slog.Default()
	}

	return e.Logger
}

func (e *Enroller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Checked before the upgrade, so a node that presents nothing at all gets a
	// plain HTTP answer rather than a WebSocket that closes a moment later.
	secret := bearer(r)
	if secret == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)

		return
	}

	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		// Accept has already written the failure to w.
		e.log().Warn("could not upgrade an enrollment", "err", err)

		return
	}
	defer ws.CloseNow() //nolint:errcheck // best-effort teardown behind the close below

	e.serve(r.Context(), ws, secret)
}

// serve runs one node's connection, from the first message to the last.
func (e *Enroller) serve(ctx context.Context, ws *websocket.Conn, secret string) {
	// The tunnel's limit applies from the first byte: a node is not trusted to
	// decide how much this process allocates.
	ws.SetReadLimit(tunnel.HeaderSize + tunnel.MaxPayload)

	description, err := describe(ctx, ws, e.handshakeTimeout())
	if err != nil {
		if errors.Is(err, errSilent) {
			e.refuse(ws, closeTimeout, "no description")

			return
		}
		e.refuse(ws, closeBadRequest, "the first message was not an enrollment request")

		return
	}

	// The port first, because everything after the enrolment is written is
	// something that cannot be taken back. Enrolling spends a use of the
	// operator's token in the same transaction that records the node, so a
	// failure after it leaves a node that never got its credential and a token
	// that will refuse it next time — which is a daemon that stops for good
	// over a port this hub could not open.
	//
	// Nothing is accepted on the port until Serve runs below, so connections
	// wait in the backlog rather than finding a tunnel that is not carrying
	// anything yet.
	listener, err := tunnel.Listen(ctx, e.Host, e.Logger)
	if err != nil {
		e.log().Error("could not open a tunnel port", "err", err)
		e.refuse(ws, closeTryAgain, "the hub could not open a port for this node")

		return
	}

	enrollment, err := e.Store.Enroll(ctx, secret, description)
	if err != nil {
		_ = listener.Close()

		if errors.Is(err, store.ErrEnroll) {
			e.refuse(ws, closeUnauthorized, "enrollment refused")

			return
		}
		// This hub failing, not this node being unwelcome — a database that was
		// busy or unwritable for a moment. Terminal here would stop the daemon
		// over something that has nothing to do with it, and nothing has been
		// committed, so its token is still good.
		e.log().Error("could not enrol a node", "err", err)
		e.refuse(ws, closeTryAgain, "the hub could not record this node")

		return
	}

	node := enrollment.Node

	answer, err := json.Marshal(protocol.EnrollResponse{
		NodeID:     node.ID,
		Credential: enrollment.Credential,
	})
	if err != nil {
		// A struct of two strings does not fail to encode.
		e.log().Error("could not encode an enrollment response", "err", err)
		_ = listener.Close()

		return
	}

	if err := ws.Write(ctx, websocket.MessageText, answer); err != nil {
		e.log().Warn("the node went away before it was told who it is",
			"node", node.ID, "err", err)
		_ = listener.Close()

		return
	}
	// The one-shot enroll command records identity and configuration but is not
	// a daemon process. It carries no instance id, opens no tunnel, and must not
	// replace or reconcile a daemon that is already running.
	if description.InstanceID == "" {
		_ = listener.Close()
		_ = ws.Close(websocket.StatusNormalClosure, "")
		return
	}

	// Stop selecting the previous daemon, and wait for its in-flight commands,
	// before reconciling what survived this instance boundary.
	e.Registry.Disconnect(node.ID)

	connected := Connected{
		Record: node, BaseURL: fmt.Sprintf("http://127.0.0.1:%d", listener.Port()),
		Token: description.Token, InstanceID: description.InstanceID,
	}
	disconnected := sync.OnceFunc(func() {
		if e.OnDisconnect != nil {
			e.OnDisconnect(connected)
		}
	})
	defer disconnected()
	registered := make(chan struct{})
	if e.OnConnect != nil {
		e.OnConnect(connected, registered)
	}
	e.Registry.Connect(node, listener, description.Token, description.InstanceID)
	close(registered)
	e.log().Info("a node connected",
		"node", node.ID, "name", node.Name, "port", listener.Port())

	// The other direction: what this node asks of the hub, on the socket it
	// just dialled. An ordinary http.Server on the streams it opens — nothing
	// about the handler knows it is not on a port.
	if e.Reports != nil {
		reports := &http.Server{
			Handler:           fromNode(node.ID, description.InstanceID, e.Reports(connected)),
			ReadHeaderTimeout: e.handshakeTimeout(),
		}

		go func() {
			// Ends when the tunnel does: Serve returns once the stream listener
			// stops accepting, which is what tearing the tunnel down does to it.
			_ = reports.Serve(listener.Streams())
		}()

		defer func() { _ = reports.Close() }()
	}

	err = listener.Serve(ctx, ws)
	// Caller validation: drop only this exact tunnel before cancelling its API
	// authority. A newer reconnect remains current and keeps its own sockets.
	e.Registry.DisconnectTunnel(node.ID, listener)
	disconnected()

	// Last seen is when the tunnel ended, not when it began: a node connected
	// for a week should not look like one last seen a week ago. The request's
	// context is finished by now — the socket it belongs to is what just ended
	// — so the write gets one that is not.
	if err := e.Store.MarkSeen(context.WithoutCancel(ctx), node.ID); err != nil {
		e.log().Warn("could not record when a node was last seen",
			"node", node.ID, "err", err)
	}
	if err != nil {
		// Not one of the refusal codes: a tunnel that failed says nothing about
		// whether this node is welcome, and a node told it is unwelcome stops
		// retrying for good.
		e.log().Warn("a node's tunnel failed", "node", node.ID, "err", err)
		_ = ws.Close(websocket.StatusInternalError, "tunnel failed")

		return
	}

	_ = ws.Close(websocket.StatusNormalClosure, "")
}

// reporter is the key the reporting node's id is carried under.
type reporter struct{}

// fromNode marks every request on this tunnel as that node instance's.
//
// Both ids come from the enrollment this socket belongs to, so a request cannot
// claim another node or an obsolete daemon process.
func fromNode(id, instanceID string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(reported(r.Context(), id, instanceID)))
	})
}

// Reported marks a context as carrying a request from this node.
//
// Exported for the tests on the other side of the handler, which need a request
// that arrived over a tunnel without standing one up. Nothing in the product
// calls it but the middleware above: a request that did not come over a tunnel
// has no business claiming it did, and there is no route that would let it.
func Reported(ctx context.Context, id string) context.Context {
	return reported(ctx, id, "ins_"+id)
}

func reported(ctx context.Context, id, instanceID string) context.Context {
	return context.WithValue(ctx, reporter{}, reportSource{nodeID: id, instanceID: instanceID})
}

// Reporting is which node a request over a tunnel came from, and whether it
// came over one at all.
func Reporting(ctx context.Context) (string, bool) {
	source, ok := ctx.Value(reporter{}).(reportSource)

	return source.nodeID, ok
}

func ReportingInstance(ctx context.Context) (string, bool) {
	source, ok := ctx.Value(reporter{}).(reportSource)

	return source.instanceID, ok
}

type reportSource struct {
	nodeID     string
	instanceID string
}

// errSilent is a node that opened a socket and said nothing.
var errSilent = errors.New("no description arrived")

// described is one attempt at reading the node's first message.
type described struct {
	request protocol.EnrollRequest
	err     error
}

// describe reads the node's first message, which has to be its description.
//
// The deadline is a timer rather than a context, because a read whose context
// expires takes the whole socket down with it — and the point of the deadline
// is to be able to say why the socket is closing.
func describe(
	ctx context.Context, ws *websocket.Conn, timeout time.Duration,
) (protocol.EnrollRequest, error) {
	// Buffered, so the read goroutine is not left holding a send when the
	// deadline has already been reported.
	attempt := make(chan described, 1)

	go func() {
		request, err := read(ctx, ws)
		attempt <- described{request: request, err: err}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case result := <-attempt:
		return result.request, result.err
	case <-timer.C:
		return protocol.EnrollRequest{}, errSilent
	}
}

func read(ctx context.Context, ws *websocket.Conn) (protocol.EnrollRequest, error) {
	kind, raw, err := ws.Read(ctx)
	if err != nil {
		return protocol.EnrollRequest{}, err //nolint:wrapcheck // the caller reports a refusal, not this
	}
	if kind != websocket.MessageText {
		return protocol.EnrollRequest{}, errors.New("the description was binary")
	}

	var description protocol.EnrollRequest
	if err := json.Unmarshal(raw, &description); err != nil {
		return protocol.EnrollRequest{}, err //nolint:wrapcheck // as above
	}

	return description, nil
}

// refuse closes the socket with a code the node can act on, and says why in the
// log rather than to the node: which of the ways a secret can be wrong it was
// is exactly what an attacker would like to know.
func (e *Enroller) refuse(ws *websocket.Conn, code websocket.StatusCode, why string) {
	e.log().Warn("enrollment refused", "code", int(code), "why", why)
	_ = ws.Close(code, why)
}

func bearer(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return ""
	}

	return strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
}
