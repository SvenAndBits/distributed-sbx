package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"

	"github.com/coder/websocket"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// ensureGuestSSHD starts the topic's guest sshd, authorises the key in the
// body and writes the session environment, then answers the login user and
// host keys. The body is a protocol.GuestSSHDEnsureCommand: the key and the
// hub's guest environment travel here rather than in headers because the
// environment can be large and multi-line. 409 is a topic whose sandbox is not
// ready; 424 is an image without sshd or with a login user locked for SSH,
// which also raises a topic notice; the body names the cause.
func (s *Server) ensureGuestSSHD(w http.ResponseWriter, r *http.Request) {
	var command protocol.GuestSSHDEnsureCommand
	if !s.decode(w, r, &command) {
		return
	}
	if command.TopicID != r.PathValue("topicId") {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("%w: command topic id does not match route", node.ErrInvalid))
		return
	}
	access, err := s.Node.EnsureGuestSSHD(r.Context(), command.TopicID, command.AuthorizedKey, command.GuestEnv)
	if errors.Is(err, node.ErrGuestSSHDMissing) || errors.Is(err, node.ErrGuestSSHDUserLocked) {
		s.fail(w, http.StatusFailedDependency, err)
		return
	}
	if err != nil {
		s.failFrom(w, err)
		return
	}
	s.respond(w, http.StatusOK, access)
}

// guestSSHDStream bridges a binary WebSocket to the topic's guest sshd, byte
// for byte, until either end closes. The sshd must already run: hubd calls
// ensureGuestSSHD first. A topic that stops, restarts or is deleted ends the
// stream; while it is open the topic is not idle-stopped. The guest is dialled
// before the upgrade, so a refusal is an HTTP status.
func (s *Server) guestSSHDStream(w http.ResponseWriter, r *http.Request) {
	guest, err := s.Node.DialGuestSSHD(r.Context(), r.PathValue("topicId"))
	if err != nil {
		s.failFrom(w, err)
		return
	}
	defer func() { _ = guest.Close() }()
	socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// hubd dials this socket and sends no Origin; authentication is the
		// node's bearer token.
		InsecureSkipVerify: true,
	})
	if err != nil {
		s.log().Debug("sshd stream: accept failed", "err", err)
		return
	}
	socket.SetReadLimit(protocol.GuestSSHDFrameMost)
	stream := websocket.NetConn(r.Context(), socket, websocket.MessageBinary)
	if err := bridge(stream, guest); err != nil {
		s.log().Debug("sshd stream ended", "topic", r.PathValue("topicId"), "err", err)
	}
}

// bridge copies bytes both ways until one direction ends, then closes both
// connections so the other direction ends too. The first copy error is the
// stream's end; a clean close reports nil.
func bridge(a, b net.Conn) error {
	var (
		wg     sync.WaitGroup
		once   sync.Once
		first  error
		closed error
	)
	pump := func(to, from net.Conn) {
		defer wg.Done()
		_, err := io.Copy(to, from)
		// Only the first end matters: the other direction ends because both
		// connections are closed here.
		once.Do(func() { first, closed = err, errors.Join(a.Close(), b.Close()) })
	}
	wg.Add(2)
	go pump(a, b)
	go pump(b, a)
	wg.Wait()
	if first == nil || errors.Is(first, net.ErrClosed) || errors.Is(first, context.Canceled) {
		return nil
	}
	return errors.Join(first, closed)
}
