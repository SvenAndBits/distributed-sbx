package hublink

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Enrolling without running the daemon.
//
// `distributed-node enroll` is a different thing from `distributed-node`, and
// the difference is the whole reason it exists: it introduces this machine to a
// hub and stops. It binds no port, so what is already running on the machine
// does not decide whether it works, and it says whether it worked in front of
// the operator rather than in a journal they have to go and find.
//
// The socket is opened and hung up again. Everything the hub records about a
// node — where to reach it, what it can spawn, which harnesses are installed —
// is re-sent by the daemon on its own next connection, so what this leaves
// behind is exactly one thing: credentials.json, which is what makes the daemon
// come up as a node the hub already knows.

// Enrollment is one introduction: a hub, whatever this machine can present to
// it, and where the credential it earns is kept.
type Enrollment struct {
	// Hub is the WebSocket URL of the hub's enrollment endpoint.
	Hub string

	// Token is an enrollment token, if the operator was given one. It is what a
	// machine the hub has never met presents, and what one whose credential has
	// been forgotten falls back to.
	Token string

	// CredentialPath is where the credential this earns is written.
	CredentialPath string

	// Describe is what this machine tells the hub about itself.
	Describe protocol.EnrollRequest

	// Own is the user the credential has to belong to, when the daemon that will
	// read it is not the process writing it. Nil is the ordinary case.
	Own *Ownership

	// NewIdentity asks for a genuinely new node rather than reconnecting as the
	// one this machine already is. It spends a use of the token, and the old
	// node's topics stay with the old node, so it is never the default.
	NewIdentity bool

	Logger *slog.Logger
}

// ErrNoSecret reports a machine with nothing to present: no credential for this
// hub and no enrollment token.
var ErrNoSecret = errors.New("hublink: no credential for that hub and no enrollment token")

// Run introduces this machine and returns the identity the hub gave it.
//
// The credential goes first, exactly as the daemon's own link does, so
// re-enrolling a machine the hub still knows keeps the node it already is — and
// costs no use of the token. The token is what it falls back to when the hub
// refuses, which is the case the daemon could never recover from on its own.
func (e Enrollment) Run(ctx context.Context) (Credentials, error) {
	known, err := LoadCredentials(e.CredentialPath)
	if err != nil {
		return Credentials{}, err
	}
	// A credential for some other hub belongs to some other node, and asking for
	// a new identity is asking for this one to be ignored.
	if known.Hub != e.Hub || e.NewIdentity {
		known = Credentials{Hub: e.Hub}
	}

	if known.Credential != "" {
		saved, err := e.present(ctx, known.Credential, known)
		if !errors.Is(err, ErrRefused) || e.Token == "" {
			return saved, err
		}

		e.log().Warn("the hub no longer knows this node; presenting the enrollment token instead",
			"hub", e.Hub, "nodeId", known.NodeID, "error", err)
		known = Credentials{Hub: e.Hub}
	}

	if e.Token == "" {
		return Credentials{}, ErrNoSecret
	}

	return e.present(ctx, e.Token, known)
}

// present runs one handshake with one secret and keeps what comes back.
func (e Enrollment) present(
	ctx context.Context, secret string, known Credentials,
) (Credentials, error) {
	ws, err := dial(ctx, e.Hub, secret)
	if err != nil {
		return Credentials{}, err
	}
	defer ws.CloseNow() //nolint:errcheck // the close below is the one that matters

	answer, err := handshake(ctx, ws, e.Describe)
	if err != nil {
		return Credentials{}, err
	}

	// A normal close rather than dropping the socket. The hub takes the end of
	// this connection as the node going away and writes down when it was last
	// seen, and a socket that simply stops looks to it like a machine that
	// crashed.
	_ = ws.Close(websocket.StatusNormalClosure, "enrolled")

	// Stamped with the version SaveCredentials will write, so that what this
	// returns is what is on disk — and so that the comparison below is against
	// the file that was loaded rather than always differing by a field the caller
	// never set.
	earned := Credentials{
		Version:    CredentialsVersion,
		Hub:        e.Hub,
		NodeID:     answer.NodeID,
		Credential: answer.Credential,
	}
	if earned == known {
		return earned, nil
	}

	if err := SaveCredentialsFor(e.CredentialPath, earned, e.Own); err != nil {
		return Credentials{}, fmt.Errorf("%w: %w", ErrCredentialLost, err)
	}

	return earned, nil
}

func (e Enrollment) log() *slog.Logger {
	if e.Logger == nil {
		return slog.Default()
	}

	return e.Logger
}
