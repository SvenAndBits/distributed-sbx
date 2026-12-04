package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// A topic's guest sshd, reached from the operator's machine (ADR 0060). The
// local helper asks for the login user and host keys, then opens a binary
// WebSocket that hubd bridges to the node, which dials the guest's loopback
// sshd. hubd copies bytes and reads none of them; SSH runs between the helper
// and the guest.
//
// Both routes ensure sshd runs and authorise the helper's key, sent in
// protocol.GuestSSHDKeyHeader, with the topic's relay environment (IDL 0108).
// Statuses: 404 unknown topic, 503 node not connected, 409 sandbox not ready
// or stopped, 424 an image without sshd or with a login user locked for SSH
// (the body names which), 400 a malformed key.

// guestSSHDAccess answers the login user and host keys of the topic's guest
// sshd, starting it and authorising the key first.
func (a *API) guestSSHDAccess(w http.ResponseWriter, r *http.Request) {
	topicID, node, ok := a.guestSSHDRequest(w, r)
	if !ok {
		return
	}
	access, ok := a.ensureGuestSSHD(w, r, node, topicID)
	if !ok {
		return
	}
	auth.WriteJSON(w, http.StatusOK, access)
}

// guestSSHDStream bridges the operator's binary WebSocket to the topic's guest
// sshd until either end closes. sshd is ensured and the node's socket opened
// before the operator's is accepted, so every refusal is an HTTP status.
func (a *API) guestSSHDStream(w http.ResponseWriter, r *http.Request) {
	topicID, node, ok := a.guestSSHDRequest(w, r)
	if !ok {
		return
	}
	if _, ok := a.ensureGuestSSHD(w, r, node, topicID); !ok {
		return
	}
	path := "/topics/" + url.PathEscape(topicID) + "/sshd/stream"
	upstream, answer, err := websocket.Dial(r.Context(), socketURL(node.BaseURL)+path, &websocket.DialOptions{ //nolint:bodyclose // an upgraded dial leaves no body to close
		HTTPClient: nodes.HTTPClient(a.Client),
		HTTPHeader: http.Header{"Authorization": {"Bearer " + node.Token}},
	})
	if err != nil {
		status := http.StatusBadGateway
		// The node's refusal, such as a sandbox that stopped since the ensure,
		// passes through; its own failures stay a gateway error.
		if answer != nil && answer.StatusCode >= http.StatusBadRequest && answer.StatusCode < http.StatusInternalServerError {
			status = answer.StatusCode
		}
		auth.WriteJSON(w, status, auth.Problem{Error: fmt.Sprintf("open the SSH stream to topic %s: %v", topicID, err)})
		return
	}
	defer func() { _ = upstream.CloseNow() }()

	// guestSSHDRequest refused any Origin, so the library's same-origin check
	// passes a request without one.
	operator, err := websocket.Accept(w, r, nil)
	if err != nil {
		a.log().Warn("sshd stream: the operator socket did not open", "topic", topicID, "error", err)
		return
	}
	defer func() { _ = operator.CloseNow() }()
	upstream.SetReadLimit(protocol.GuestSSHDFrameMost)
	operator.SetReadLimit(protocol.GuestSSHDFrameMost)

	relay(r.Context(), a.log(), path, operator, upstream)
}

// guestSSHDRequest checks who is asking and for which topic, answering the
// request itself when it is refused.
func (a *API) guestSSHDRequest(w http.ResponseWriter, r *http.Request) (string, nodes.Connected, bool) {
	// Caller validation: these routes give a shell, and no web page may open
	// them with the operator's cookie. Browsers send Origin on every
	// cross-origin request and WebSocket, and hubd serves no page of its own.
	if r.Header.Get("Origin") != "" {
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "SSH routes refuse requests with an Origin header"})
		return "", nodes.Connected{}, false
	}
	// Caller validation: the gate accepts the session cookie too, which a
	// browser attaches on its own. Only a caller that holds the operator token
	// and sends it in the Authorization header gets a shell.
	if !a.Auth.Sessions.Valid(r.Context(), auth.Bearer(r)) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		auth.WriteJSON(w, http.StatusUnauthorized, auth.Problem{Error: "SSH routes require the operator token in the Authorization header"})
		return "", nodes.Connected{}, false
	}
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	switch {
	case err != nil:
		a.fail(w, r, "could not read that topic", err)
		return "", nodes.Connected{}, false
	case !found:
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})
		return "", nodes.Connected{}, false
	}
	node, connected := a.Nodes.Get(topic.NodeID)
	if !connected {
		auth.WriteJSON(w, http.StatusServiceUnavailable, auth.Problem{Error: "that topic's node is not connected to this hub"})
		return "", nodes.Connected{}, false
	}
	return topic.ID, node, true
}

// guestSSHDKey is the helper's public key from the request header, reduced to
// "ssh-ed25519 AAAA…".
func guestSSHDKey(r *http.Request) (string, error) {
	values := r.Header.Values(protocol.GuestSSHDKeyHeader)
	// Caller validation: the node authorises exactly one key per connect.
	if len(values) != 1 {
		return "", fmt.Errorf("%s must carry one public key", protocol.GuestSSHDKeyHeader)
	}
	key, err := sshkeys.PublicKey(values[0])
	if err != nil {
		return "", fmt.Errorf("%s: %w", protocol.GuestSSHDKeyHeader, err)
	}
	// Caller validation: the helper holds an Ed25519 key (IDL 0108).
	if key.Type() != ssh.KeyAlgoED25519 {
		return "", fmt.Errorf("%s must be an ssh-ed25519 key, not %s", protocol.GuestSSHDKeyHeader, key.Type())
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), nil
}

// ensureGuestSSHD asks the node to start the topic's guest sshd and authorise
// the request's key, with the topic's relay environment, as a terminal opens
// with it.
func (a *API) ensureGuestSSHD(w http.ResponseWriter, r *http.Request, node nodes.Connected, topicID string) (protocol.GuestSSHDAccess, bool) {
	key, err := guestSSHDKey(r)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return protocol.GuestSSHDAccess{}, false
	}
	guestEnv, err := a.Store.GuestRelayEnv(r.Context(), topicID)
	if err != nil {
		a.fail(w, r, "could not read the topic's relay environment", err)
		return protocol.GuestSSHDAccess{}, false
	}
	var access protocol.GuestSSHDAccess
	if err := a.sendJSON(r.Context(), node, http.MethodPost, "/topics/"+url.PathEscape(topicID)+"/sshd",
		protocol.GuestSSHDEnsureCommand{TopicID: topicID, AuthorizedKey: key, GuestEnv: guestEnv}, &access); err != nil {
		var refused nodeResponseError
		// The node's refusal passes through: 409 not ready, 424 no sshd or a
		// locked login user, with the node's message naming the cause.
		if errors.As(err, &refused) && refused.status < http.StatusInternalServerError {
			auth.WriteJSON(w, refused.status, auth.Problem{Error: fmt.Sprintf("start the guest sshd in topic %s: %v", topicID, err)})
			return protocol.GuestSSHDAccess{}, false
		}
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: fmt.Sprintf("start the guest sshd in topic %s: %v", topicID, err)})
		return protocol.GuestSSHDAccess{}, false
	}
	return access, true
}
