// Package hublink keeps a node connected to the hub that claimed it.
//
// The node dials; the hub never dials back. One socket carries the whole
// relationship: an enrollment handshake, and then tunnel frames for as long as
// the connection lasts. When it drops, this package dials again.
package hublink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// Close codes the hub uses to refuse a node. They mirror the HTTP statuses they
// are named after; the 4000 range is the application's to define.
const (
	closeUnauthorized = 4401
	closeBadRequest   = 4400
)

// handshakeTimeout bounds the exchange before the tunnel starts. A hub that
// accepts the socket and then says nothing must not hold the node forever.
const handshakeTimeout = 30 * time.Second

// Default retry pacing. A node that cannot reach its hub retries until it can:
// the hub being down is the normal reason, and it comes back.
const (
	defaultRetryDelay = time.Second
	defaultRetryMax   = 30 * time.Second
)

// ErrRefused reports a hub that will not have this node. It is deliberately
// terminal: retrying a spent enrollment token only fills a log, and the
// operator has to issue another one either way.
var ErrRefused = errors.New("hublink: the hub refused this node")

// ErrCredentialLost reports a credential the hub issued and this node could not
// keep. It is terminal for the same reason: the enrollment token that earned it
// is spent, so every later attempt would be refused, and a node looping on a
// refusal hides the one problem worth fixing — that its state is not writable.
var ErrCredentialLost = errors.New("hublink: the issued credential could not be saved")

// ErrUnenrolled reports a node with nothing left to present: no enrollment
// token, and either no credential or one the hub would not take.
//
// It is the one refusal that is not terminal, and that is the whole point.
// `distributed-node enroll` writes the credential this link reads, so a daemon
// that came up before its machine was enrolled — the ordinary order wherever
// the service starts at boot — connects on its next attempt instead of needing
// a restart to notice the file that was put there to fix it. No enrollment
// token is spent by waiting, because a node in this state holds none.
//
// It costs the hub a refused connection every retry, and a node that was
// deliberately forgotten keeps knocking rather than falling silent. That is the
// price of the recovery: from inside a node, a hub that was reset and a hub that
// forgot it are the same event. ARCHITECTURE.md records the trade.
var ErrUnenrolled = errors.New("hublink: this node is not enrolled")

// Link is a node's connection to its hub, including reconnection.
type Link struct {
	// Hub is the WebSocket URL of the hub's enrollment endpoint.
	Hub string

	// Target is this node's own API address. Every stream the hub opens is
	// dialled against it.
	Target string

	// Token is the enrollment token, used only until the hub issues a
	// credential. After that it is ignored.
	Token string

	// CredentialPath is where the issued credential is kept between runs. It is
	// what makes a restarted node the same node.
	CredentialPath string

	// Describe is what this node tells the hub about itself. The hub records it
	// afresh on every connection.
	Describe protocol.EnrollRequest

	// Enrolled, if set, is told the identity the hub gave this node, every time
	// it connects. A node has no name for itself worth having: the hub issues
	// the one the operator sees, and it is the one an agent must be handed.
	Enrolled func(nodeID string)

	// Uplink, if set, is where each connection is published so that the rest of
	// the daemon can make requests of the hub over it.
	//
	// It belongs here rather than beside a connection because connections come
	// and go and this does not: the node reports what its topics are doing for
	// as long as it runs, across every reconnection underneath.
	Uplink *tunnel.Uplink

	// Ready, if set, runs after Uplink publication on every successful connection,
	// including reconnects. It must return promptly, typically by coalescing a
	// worker notification. Its context is canceled when that connection ends;
	// retaining it does not grant access to a replacement connection.
	Ready func(context.Context)

	// RetryDelay is the first pause after a failed connection; each further
	// failure doubles it up to RetryMax.
	RetryDelay time.Duration
	RetryMax   time.Duration

	Logger *slog.Logger

	// state is what this link is doing now, published for the diagnostic
	// socket. Written only by Run's loop and by connect, read by anybody —
	// see state.go.
	state state
}

// Run keeps the node connected until the context ends or the hub refuses it.
func (l *Link) Run(ctx context.Context) error {
	log := l.logger()
	delay := l.retryDelay()

	// Whether the last attempt found nothing to present. A node with no
	// enrollment sits here until an operator acts, so it says so once: repeating
	// it every retry buries the log that says what to do.
	waiting := false

	for {
		started := time.Now()
		l.attempting()
		err := l.connect(ctx)
		l.ended(time.Now(), err)

		switch {
		case ctx.Err() != nil:
			return nil //nolint:nilerr // stopping is what the caller asked for
		case errors.Is(err, ErrRefused), errors.Is(err, ErrCredentialLost):
			return err
		case errors.Is(err, ErrUnenrolled):
			if !waiting {
				log.Info("waiting to be enrolled", "hub", l.Hub,
					"credentials", l.CredentialPath, "error", err)
			}
			waiting = true
		case err != nil:
			waiting = false
			log.Warn("hub connection ended", "error", err)
		default:
			waiting = false
			log.Info("hub connection ended")
		}

		// A connection that lasted is evidence the hub is fine, so the next
		// failure starts from the short delay rather than from wherever the
		// last outage left off.
		if time.Since(started) > l.retryMax() {
			delay = l.retryDelay()
		}

		if !waiting {
			log.Info("reconnecting to the hub", "in", delay)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}

		delay = min(delay*2, l.retryMax())
	}
}

// connect runs one connection: dial, enroll, then serve tunnel frames until the
// socket ends.
//
// The credential goes first when this machine holds one, and the enrollment
// token is what it falls back to when the hub will not take it. That fallback is
// the whole of "the hub was reset": without it a node holding a credential
// nothing recognises would present it forever and never reach the token beside
// it, however many it was given.
//
// The order matters the other way too. A credential the hub does recognise
// reconnects as the same node and spends no use of the token, so re-enrolling a
// machine keeps its identity — and the operator's topics with it — rather than
// leaving behind a second row nothing will ever connect to.
func (l *Link) connect(ctx context.Context) error {
	credentials, err := LoadCredentials(l.CredentialPath)
	if err != nil {
		return err
	}

	// Credentials belong to the hub that issued them. Presenting them to a
	// different one would at best fail and at worst leak them.
	if credentials.Hub != l.Hub {
		credentials = Credentials{Hub: l.Hub}
	}

	if credentials.Credential != "" {
		err := l.present(ctx, credentials.Credential, credentials)
		if !errors.Is(err, errCredentialRefused) {
			return err
		}

		// The refusal is deliberately not passed on: a node with nothing else to
		// present is waiting for an enrollment, not finished. Terminal here is
		// what left a reset hub's nodes dark until somebody restarted them.
		//
		// What the hub meant by it is not claimed. A close code says a node is
		// not welcome and nothing about why, so this reports what happened —
		// the credential was refused — rather than the likeliest reason for it.
		if l.Token == "" {
			return fmt.Errorf("%w: the hub refused this node's credential", ErrUnenrolled)
		}

		l.logger().Warn("the hub no longer knows this node; enrolling again with the token",
			"hub", l.Hub, "nodeId", credentials.NodeID, "error", err)
		credentials = Credentials{Hub: l.Hub}
	}

	if l.Token == "" {
		return fmt.Errorf("%w: no credential and no enrollment token", ErrUnenrolled)
	}

	return l.present(ctx, l.Token, credentials)
}

// errCredentialRefused is a refusal that arrived while the secret was being
// presented, which is the only kind worth falling back from.
//
// The distinction matters because `refusal` also wraps the serving phase: a
// close code arriving in the middle of a working connection would otherwise read as
// "this hub does not know me", and the node would spend an enrollment token and
// come back as a second node. The hub never sends one there — a tunnel that
// failed says nothing about whether a node is welcome, so `hubd/nodes` uses
// StatusInternalError deliberately — but the fallback should be no broader than
// the case it was written for, and the log line it prints is a claim about why.
var errCredentialRefused = errors.New("hublink: the hub refused this credential")

// present runs one attempt with one secret: dial, describe this node, keep
// whatever identity comes back, then serve tunnel frames until the socket ends.
func (l *Link) present(ctx context.Context, secret string, known Credentials) error {
	ws, err := dial(ctx, l.Hub, secret)
	if err != nil {
		return presenting(err)
	}
	defer ws.CloseNow() //nolint:errcheck // best-effort teardown; the error below is the one that matters

	answer, err := handshake(ctx, ws, l.Describe)
	if err != nil {
		return presenting(err)
	}

	if answer.Credential != known.Credential || answer.NodeID != known.NodeID {
		saved := Credentials{Hub: l.Hub, NodeID: answer.NodeID, Credential: answer.Credential}
		if err := SaveCredentials(l.CredentialPath, saved); err != nil {
			return fmt.Errorf("%w: %w", ErrCredentialLost, err)
		}
	}

	l.logger().Info("enrolled with the hub", "hub", l.Hub, "nodeId", answer.NodeID)

	if l.Enrolled != nil {
		l.Enrolled(answer.NodeID)
	}

	// Up, as far as this node can tell: the hub has accepted it and the tunnel
	// is about to be served. Recorded here rather than after dial, because a
	// socket that opens and is then refused is not a connection.
	l.connected(time.Now())

	return refusal(tunnel.ServeWithReady(ctx, ws, l.Target, l.Logger, l.Uplink, func(connection context.Context) {
		l.logger().Info("hub control connection ready", "hub", l.Hub, "nodeId", answer.NodeID)
		// Caller configuration: the connection-ready callback is optional.
		if l.Ready != nil {
			l.Ready(connection)
		}
	}))
}

// dial opens the enrollment socket, presenting secret.
func dial(ctx context.Context, hub, secret string) (*websocket.Conn, error) {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+secret)

	// A successful upgrade hijacks the connection and leaves the response body
	// nil, so there is nothing to close.
	ws, response, err := websocket.Dial(ctx, hub, //nolint:bodyclose // see above
		&websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		if response != nil && response.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: %s", ErrRefused, response.Status)
		}

		return nil, fmt.Errorf("dial hub %s: %w", hub, err)
	}

	return ws, nil
}

// handshake sends a node's description and reads back its identity.
func handshake(
	ctx context.Context, ws *websocket.Conn, describe protocol.EnrollRequest,
) (protocol.EnrollResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	// The tunnel's limit applies from the first byte: the hub is not trusted to
	// decide how much this process allocates.
	ws.SetReadLimit(tunnel.HeaderSize + tunnel.MaxPayload)

	described, err := json.Marshal(describe)
	if err != nil {
		return protocol.EnrollResponse{}, fmt.Errorf("encode enrollment request: %w", err)
	}

	if err := ws.Write(ctx, websocket.MessageText, described); err != nil {
		return protocol.EnrollResponse{}, refusal(fmt.Errorf("send enrollment request: %w", err))
	}

	kind, raw, err := ws.Read(ctx)
	if err != nil {
		return protocol.EnrollResponse{}, refusal(fmt.Errorf("read enrollment response: %w", err))
	}
	if kind != websocket.MessageText {
		return protocol.EnrollResponse{}, errors.New("hublink: the hub answered with a binary message")
	}

	var answer protocol.EnrollResponse
	if err := json.Unmarshal(raw, &answer); err != nil {
		return protocol.EnrollResponse{}, fmt.Errorf("parse enrollment response: %w", err)
	}
	if answer.NodeID == "" || answer.Credential == "" {
		return protocol.EnrollResponse{}, errors.New("hublink: the hub issued no identity")
	}

	return answer, nil
}

// presenting marks a refusal as one that happened while this node was still
// introducing itself, so that it — and nothing later — can be fallen back from.
//
// ErrRefused stays wrapped in either case: whether Run gives up does not change,
// and neither does what a caller sees.
func presenting(err error) error {
	if errors.Is(err, ErrRefused) {
		return fmt.Errorf("%w: %w", errCredentialRefused, err)
	}

	return err
}

// refusal marks the errors that mean this node is not welcome, so Run stops
// instead of retrying something that cannot start working.
func refusal(err error) error {
	switch websocket.CloseStatus(err) {
	case closeUnauthorized, closeBadRequest:
		return fmt.Errorf("%w: %w", ErrRefused, err)
	default:
		return err
	}
}

func (l *Link) logger() *slog.Logger {
	if l.Logger == nil {
		return slog.Default()
	}
	return l.Logger
}

func (l *Link) retryDelay() time.Duration {
	if l.RetryDelay <= 0 {
		return defaultRetryDelay
	}
	return l.RetryDelay
}

func (l *Link) retryMax() time.Duration {
	if l.RetryMax <= 0 {
		return defaultRetryMax
	}
	return max(l.RetryMax, l.retryDelay())
}
