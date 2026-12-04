package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The attach socket, browser ↔ hub ↔ tunnel ↔ node.
//
// The hub copies messages between two WebSockets and reads none of them. The
// frames are the daemon's own — a snapshot, terminal bytes, a resize — and the
// hub having no opinion about them is what keeps the protocol in one place: if
// the terminal grows a new frame type, nothing here changes.
//
// The only thing added on the way through is the node's credential, which the
// browser is never given.
//
// This is the one endpoint outside the gate, and not because it is public. The
// browser's WebSocket constructor cannot set an Authorization header and a
// session token in a query string ends up in every access log between here and
// there, so the app asks for a ticket over an ordinary authenticated request
// and spends it here. A ticket is good once, for thirty seconds, for one node.

// Close codes. The 4000 range is the application's to define.
//
// These are the attach socket's, and they are read by the browser. The
// enrollment socket has its own set in hubd/nodes, read by the node daemon —
// 4503 means something different there, because they are different
// conversations with different listeners on the other end.
const (
	closeNodeHungUp = 4502
	closeNodeGone   = 4503
)

// Ticket is a pass for one attach socket.
type Ticket struct {
	Ticket string `json:"ticket"`
	// ExpiresIn is how many seconds it is good for, so an app that sits on one
	// knows to ask again rather than watch a socket fail.
	ExpiresIn int `json:"expiresIn"`
}

// issueNodeTicket mints a pass for a terminal socket, which has no Hub-owned
// record from which to derive its node — so the node is named in the path, and
// whether it is connected is this handler's own question.
func (a *API) issueNodeTicket(w http.ResponseWriter, r *http.Request) {
	node, connected := a.Nodes.Get(r.PathValue("id"))
	if !connected {
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "that node is not connected to this hub"})

		return
	}

	pass, ok := a.mintTicket(w, r, node)
	if !ok {
		return
	}

	auth.WriteJSON(w, http.StatusOK, pass)
}

// mintTicket issues a pass for one connected node, or answers the request
// itself and reports that it did.
func (a *API) mintTicket(w http.ResponseWriter, r *http.Request, node nodes.Connected) (Ticket, bool) {
	ticket, err := a.Auth.Tickets.Issue(node.Record.ID)
	if err != nil {
		a.fail(w, r, "could not issue a ticket", err)

		return Ticket{}, false
	}

	return Ticket{
		Ticket:    ticket,
		ExpiresIn: int(auth.TicketLifetime.Seconds()),
	}, true
}

// attachTerminal joins a browser to a topic terminal's login shell for as long
// as both live. The hub reads no frames.
func (a *API) attachTerminal(w http.ResponseWriter, r *http.Request) {
	a.attachTo(w, r, "/terminals/"+r.PathValue("terminalId")+"/attach")
}

// attachTo joins a browser socket to a node socket for as long as both live.
func (a *API) attachTo(w http.ResponseWriter, r *http.Request, path string) {
	// Before the ticket is even looked at: a socket opened by a page on an
	// origin this hub does not answer is not this operator's, whatever it
	// carries — and refusing here means such a page cannot burn a ticket.
	if !a.Auth.Config.Allowed(r.Header.Get("Origin")) {
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "origin is not allowed by this hub"})

		return
	}

	id := r.PathValue("id")
	if !a.Auth.Tickets.Spend(r.URL.Query().Get("ticket"), id) {
		auth.WriteJSON(w, http.StatusUnauthorized, auth.Problem{Error: "invalid attachment ticket"})

		return
	}

	node, connected := a.Nodes.Get(id)
	if !connected {
		// Answered before the upgrade: a browser asking for a node the hub
		// cannot reach deserves a status code, not a socket that shuts a moment
		// later.
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "that node is not connected to this hub"})

		return
	}

	// The node's socket is opened first, and its failure is an HTTP status
	// rather than a socket that closes on arrival. It also means there is no
	// window in which the browser can type into a socket with nowhere to go, so
	// nothing here has to hold keystrokes.
	target := socketURL(node.BaseURL) + path
	upstream, _, err := websocket.Dial(r.Context(), target, &websocket.DialOptions{ //nolint:bodyclose // an upgraded dial leaves no body to close
		HTTPClient: nodes.HTTPClient(a.Client),
		HTTPHeader: http.Header{"Authorization": {"Bearer " + node.Token}},
	})
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "could not reach that node: " + err.Error()})

		return
	}
	defer func() { _ = upstream.CloseNow() }()

	browser, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The origin was verified above by the same rule CORS applies. The
		// library's own check compares the Origin host only and cannot say
		// "any host under one scheme", which is what the desktop app's
		// per-profile `app://` origins need, so it is told to stand down.
		InsecureSkipVerify: true,
	})
	if err != nil {
		a.log().Warn("attach: the browser socket did not open", "error", err)

		return
	}
	defer func() { _ = browser.CloseNow() }()

	// The node's frames are unbounded — the library's default 32KB limit here
	// killed every attach whose opening snapshot rendered larger than that. The
	// browser's are input, capped at the same bound the node itself enforces,
	// so a frame the node would refuse anyway is not buffered whole here first.
	upstream.SetReadLimit(-1)
	browser.SetReadLimit(protocol.InputFrameMost)

	relay(r.Context(), a.log(), path, browser, upstream)
}

// relay copies messages both ways until either end stops.
//
// Either end going takes the other with it: half an attach is no use to anyone,
// and a socket nobody is reading is a leak.
func relay(ctx context.Context, log *slog.Logger, path string, browser, upstream *websocket.Conn) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	// Whichever direction fails first decides how the browser is told. A node
	// that went away is a different thing to the operator than a tab that
	// closed, and only the hub is in a position to say which happened.
	fromNode := make(chan error, 1)
	go func() { fromNode <- copyMessages(ctx, browser, upstream) }()

	toNode := make(chan error, 1)
	go func() { toNode <- copyMessages(ctx, upstream, browser) }()

	select {
	case err := <-fromNode:
		status, reason := passOn(err)
		// The node ending an attach it did not finish cleanly is the trail an
		// operator follows when a terminal keeps dropping, so it is said at
		// Warn — but only when it really was the node. This channel also
		// carries a failed delivery to the browser and the relay's own
		// cancellation, and a line blaming the node for either would send that
		// operator to the wrong end of the wire.
		if blamesTheNode(err, status) {
			log.Warn("attach: the node ended the stream", "path", path,
				"status", int(status), "reason", reason)
		} else {
			log.Debug("attach: the stream ended", "path", path, "err", err)
		}
		_ = browser.Close(status, reason)
	case err := <-toNode:
		// The browser stopped. Closing the node's socket is what the deferred
		// CloseNow does; there is nobody left to tell — switching terminals does
		// this on every switch, so it is not worth a line above Debug.
		log.Debug("attach: the browser went away", "path", path, "err", err)
	case <-ctx.Done():
	}
}

// blamesTheNode says whether the end of the node→browser direction is worth a
// warning about the node: it is when the node itself ended the stream other
// than cleanly. A failed write toward the browser, the relay's own
// cancellation, and a normal closure are not that.
func blamesTheNode(err error, status websocket.StatusCode) bool {
	return !errors.Is(err, errDeliver) &&
		!errors.Is(err, context.Canceled) &&
		status != websocket.StatusNormalClosure
}

// errDeliver marks an error that came from writing to the destination socket
// rather than reading the source, so the relay can say which end failed.
var errDeliver = errors.New("could not deliver")

// copyMessages moves every message from one socket to the other, unread.
func copyMessages(ctx context.Context, to, from *websocket.Conn) error {
	for {
		kind, data, err := from.Read(ctx)
		if err != nil {
			return err //nolint:wrapcheck // the caller reads the close status out of it
		}

		if err := to.Write(ctx, kind, data); err != nil {
			return fmt.Errorf("%w: %w", errDeliver, err)
		}
	}
}

// passOn turns the end of the node's socket into a close the hub may send.
//
// The three cases are worth keeping apart, because they are three different
// things for the operator to read: the node closed and said why, the node
// closed and said nothing, and the node stopped being there at all.
//
// StatusNoStatusRcvd and StatusAbnormalClosure mean the peer never sent a code,
// and passing either on verbatim is a protocol error of its own.
func passOn(err error) (websocket.StatusCode, string) {
	var closed websocket.CloseError
	if !errors.As(err, &closed) {
		return closeNodeGone, "the node is not answering"
	}

	switch closed.Code {
	case websocket.StatusNoStatusRcvd, websocket.StatusAbnormalClosure:
		reason := closed.Reason
		if reason == "" {
			reason = "the node hung up"
		}

		return closeNodeHungUp, reason
	default:
		return closed.Code, closed.Reason
	}
}
