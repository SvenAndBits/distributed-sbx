package api_test

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

// The attach socket, end to end: a real browser socket to a real hub to a real
// node socket, with a real ticket in between.

// echo is a node whose attach endpoint sends back whatever it is given, and
// records the credential it was reached with.
func echo(t *testing.T, saw chan<- string) http.Handler {
	t.Helper()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw <- r.Header.Get("Authorization")

		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("the node could not accept: %v", err)

			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(-1)

		for {
			kind, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if string(data) == "goodbye" {
				_ = conn.Close(websocket.StatusNormalClosure, "the shell exited")

				return
			}
			if err := conn.Write(r.Context(), kind, data); err != nil {
				return
			}
		}
	})
}

// ticket asks the hub for a pass for one node's terminal sockets.
func (h *hub) ticket(nodeID string) api.Ticket {
	h.t.Helper()

	var pass api.Ticket
	h.call(http.MethodPost, "/api/nodes/"+nodeID+"/attach-ticket", nil, http.StatusOK, &pass)

	return pass
}

// attachTerminal is the fixture terminal every attach test opens.
const attachTerminal = "trm_1"

func (h *hub) attach(id, terminalID, pass string) (*websocket.Conn, *http.Response, error) {
	h.t.Helper()

	url := "ws" + strings.TrimPrefix(h.url, "http") +
		"/attach/" + id + "/terminals/" + terminalID + "?ticket=" + pass

	conn, response, err := websocket.Dial(h.t.Context(), url, &websocket.DialOptions{ //nolint:bodyclose // an upgraded dial leaves no body, and a failed one is closed by the caller
		HTTPHeader: http.Header{"Origin": {appOrigin}},
	})

	return conn, response, err //nolint:wrapcheck // a test reads the status out of it
}

func TestAnAttachedSocketCarriesFramesBothWays(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	pass := h.ticket(n.record.ID)
	conn, _, err := h.attach(n.record.ID, attachTerminal, pass.Ticket)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	// The node's own credential, added by the hub and never held by the browser.
	if got := <-saw; got != "Bearer "+n.token {
		t.Fatalf("the node saw %q", got)
	}

	if err := conn.Write(t.Context(), websocket.MessageBinary, []byte("ls\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	kind, data, err := conn.Read(t.Context())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if kind != websocket.MessageBinary || string(data) != "ls\n" {
		t.Fatalf("got %v %q", kind, data)
	}

	// A text frame is the daemon's protocol rather than terminal bytes, and the
	// hub is supposed to have no opinion about either.
	if err := conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"resize"}`)); err != nil {
		t.Fatalf("write: %v", err)
	}

	kind, data, err = conn.Read(t.Context())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if kind != websocket.MessageText || string(data) != `{"type":"resize"}` {
		t.Fatalf("got %v %q", kind, data)
	}
}

func TestATerminalTicketIsIssuedForItsNode(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", http.NotFoundHandler())

	var pass api.Ticket
	h.call(http.MethodPost, "/api/nodes/"+n.record.ID+"/attach-ticket", nil, http.StatusOK, &pass)
	if pass.Ticket == "" {
		t.Fatal("the hub issued no terminal ticket")
	}
}

func TestAFrameBiggerThanTheLibraryDefaultSurvivesTheRelay(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	pass := h.ticket(n.record.ID)
	conn, _, err := h.attach(n.record.ID, attachTerminal, pass.Ticket)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	<-saw

	// A snapshot of a busy screen is one message well past the library's 32KB
	// default read limit, and the hub relaying it unread must not be the thing
	// that bounds it. This frame makes the round trip through both of the hub's
	// sockets, so it covers the paste direction too.
	big := bytes.Repeat([]byte("x"), 64*1024)
	conn.SetReadLimit(-1)

	if err := conn.Write(t.Context(), websocket.MessageBinary, big); err != nil {
		t.Fatalf("write: %v", err)
	}

	_, data, err := conn.Read(t.Context())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(data, big) {
		t.Fatalf("got %d bytes back, want %d", len(data), len(big))
	}
}

func TestTheNodeHangingUpClosesTheBrowsersSocket(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	pass := h.ticket(n.record.ID)
	conn, _, err := h.attach(n.record.ID, attachTerminal, pass.Ticket)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	<-saw

	if err := conn.Write(t.Context(), websocket.MessageBinary, []byte("goodbye")); err != nil {
		t.Fatalf("write: %v", err)
	}

	_, _, err = conn.Read(t.Context())
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("closed with %v (%v)", websocket.CloseStatus(err), err)
	}

	var closed websocket.CloseError
	if errors.As(err, &closed) && closed.Reason != "the shell exited" {
		t.Fatalf("the node's reason did not survive: %q", closed.Reason)
	}
}

func TestATicketIsGoodOnce(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 2)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	pass := h.ticket(n.record.ID)

	first, _, err := h.attach(n.record.ID, attachTerminal, pass.Ticket)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	defer func() { _ = first.CloseNow() }()

	_, response, err := h.attach(n.record.ID, attachTerminal, pass.Ticket)
	if err == nil {
		t.Fatal("a spent ticket opened a second socket")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the second attempt got %v", response)
	}
	_ = response.Body.Close()
}

func TestATicketIsNoGoodForAnotherNode(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 2)
	h := newHub(t, "")
	mine := h.online("mine", echo(t, saw))
	theirs := h.online("theirs", echo(t, saw))

	_, response, err := h.attach(theirs.record.ID, attachTerminal, h.ticket(mine.record.ID).Ticket)
	if err == nil {
		t.Fatal("a ticket for one node opened a socket to another")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %v", response)
	}
	_ = response.Body.Close()
}

func TestASocketWithNoTicketIsRefused(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	_, response, err := h.attach(n.record.ID, attachTerminal, "")
	if err == nil {
		t.Fatal("a socket opened with no ticket at all")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %v", response)
	}
	_ = response.Body.Close()
}

// A ticket names a node, and it is minted inside the gate — so asking for one
// is something only a logged-in operator can do.
func TestAskingForATicketNeedsALogin(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	h.token = ""
	response := h.raw(http.MethodPost, "/api/nodes/"+n.record.ID+"/attach-ticket", nil)
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %d", response.StatusCode)
	}
}

// The terminal's ticket names a node in its path, so an absent one is a bad
// gateway.
func TestATerminalTicketForANodeThatIsNotConnectedIsABadGateway(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	record := h.enroll("an absent node")

	h.call(http.MethodPost, "/api/nodes/"+record.ID+"/attach-ticket",
		nil, http.StatusBadGateway, nil)
}

// A browser asking for a node the hub cannot reach deserves a status code, not
// a socket that shuts a moment later. Here the node is in the fleet but its
// server has stopped, which is exactly the race a tunnel makes possible.
func TestANodeThatStoppedAnsweringIsABadGatewayNotADeadSocket(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	pass := h.ticket(n.record.ID)
	n.server.Close()

	_, response, err := h.attach(n.record.ID, attachTerminal, pass.Ticket)
	if err == nil {
		t.Fatal("a socket opened to a node that is not there")
	}
	if response == nil || response.StatusCode != http.StatusBadGateway {
		t.Fatalf("got %v", response)
	}
	_ = response.Body.Close()
}

// The hub's own origin allowlist covers the upgrade too. A socket opened by a
// page the hub does not answer is not this operator's, whatever it carries.
func TestASocketFromAnUnknownOriginIsRefused(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	pass := h.ticket(n.record.ID)
	url := "ws" + strings.TrimPrefix(h.url, "http") +
		"/attach/" + n.record.ID + "/terminals/" + attachTerminal + "?ticket=" + pass.Ticket

	_, response, err := websocket.Dial(t.Context(), url, &websocket.DialOptions{ //nolint:bodyclose // closed below
		HTTPHeader: http.Header{"Origin": {"http://somewhere.else"}},
	})
	if err == nil {
		t.Fatal("a page on another origin opened an attach socket")
	}
	if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("got %v", response)
	}
	_ = response.Body.Close()

	// And the ticket it presented was not spent on the way to being refused,
	// which is what putting the origin check first is for.
	conn, _, err := h.attach(n.record.ID, attachTerminal, pass.Ticket)
	if err != nil {
		t.Fatalf("the refused attempt burned the ticket: %v", err)
	}
	_ = conn.CloseNow()
}

// The desktop app opens its socket from a per-profile origin the hub has never
// heard of by name, and the upgrade admits it on its scheme alone — the same
// rule CORS applies, applied before the library's own host check would have
// refused it after the ticket was already spent.
func TestASocketFromADesktopProfileOriginOpens(t *testing.T) {
	t.Parallel()

	saw := make(chan string, 1)
	h := newHub(t, "")
	n := h.online("a node", echo(t, saw))

	pass := h.ticket(n.record.ID)
	url := "ws" + strings.TrimPrefix(h.url, "http") +
		"/attach/" + n.record.ID + "/terminals/" + attachTerminal + "?ticket=" + pass.Ticket

	conn, _, err := websocket.Dial(t.Context(), url, &websocket.DialOptions{ //nolint:bodyclose // an upgraded dial leaves no body to close
		HTTPHeader: http.Header{"Origin": {"app://hub-0a1b2c3d"}},
	})
	if err != nil {
		t.Fatalf("a desktop profile origin was refused: %v", err)
	}
	_ = conn.CloseNow()
}
