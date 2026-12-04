package claudedesktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// streamChunk is the most read from standard input per WebSocket message,
// below protocol.GuestSSHDFrameMost.
const streamChunk = 32 << 10

// Connect is the SSH ProxyCommand for a topic. It asks the hub for the
// guest sshd's login user and host keys, writes the host keys into the
// helper's known_hosts under the topic's alias, then carries standard input
// and output over the hub's binary WebSocket until either side ends. The
// host keys are written before any SSH byte flows, because ssh checks them as
// soon as the server's first bytes arrive.
//
// sshUser is the user ssh logs in as (%r); a user other than the topic's
// fails with a message, after the user cache is updated for the next sync.
func Connect(ctx context.Context, paths Paths, topicID, sshUser string, stdin io.Reader, stdout io.Writer) error {
	return connect(ctx, paths, topicID, sshUser, stdin, stdout, hubTimeout)
}

// connect is Connect with the bound on the stream's WebSocket dial, the
// upgrade included; the stream after it has no bound.
func connect(ctx context.Context, paths Paths, topicID, sshUser string, stdin io.Reader, stdout io.Writer, dialTimeout time.Duration) error {
	// Caller validation: the topic id becomes part of the alias and the URL.
	if !topicIDPattern.MatchString(topicID) {
		return fmt.Errorf("%q is not a topic id", topicID)
	}
	creds, err := loadLogin(paths)
	if err != nil {
		return err
	}
	key, err := publicKey(paths)
	if err != nil {
		return err
	}
	client := newHubClient(creds.Hub, creds.Token)
	access, err := client.sshdAccess(ctx, topicID, key)
	if err != nil {
		return connectRefusal(topicID, err)
	}
	if err := recordAccess(paths, Alias(HubID(creds.Hub), topicID), topicID, access); err != nil {
		return err
	}
	if sshUser != "" && sshUser != access.User {
		return fmt.Errorf("topic %s logs in as %s, not %s: the SSH configuration uses %s after the next sync, within 10 seconds; connect again then", topicID, access.User, sshUser, access.User)
	}

	// A hub that accepts the connection and stalls the upgrade would hang
	// ssh's ProxyCommand; the dial context ends with the handshake, and the
	// socket does not use it after.
	dialCtx, cancelDial := context.WithTimeout(ctx, dialTimeout)
	socket, response, err := websocket.Dial(dialCtx, socketURL(creds.Hub)+sshdPath(topicID)+"/stream", &websocket.DialOptions{
		HTTPClient: client.streamHTTP(),
		HTTPHeader: http.Header{
			"Authorization":             {"Bearer " + creds.Token},
			protocol.GuestSSHDKeyHeader: {key},
		},
	})
	cancelDial()
	if err != nil {
		if response != nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, hubAnswerMost))
			_ = response.Body.Close()
			return connectRefusal(topicID, refusal(response.StatusCode, body))
		}
		return fmt.Errorf("open the SSH stream to topic %s: %w", topicID, err)
	}
	defer func() { _ = socket.CloseNow() }()
	socket.SetReadLimit(protocol.GuestSSHDFrameMost)
	return bridgeStream(ctx, socket, stdin, stdout)
}

// streamHTTP is the HTTP client of the stream: no overall timeout, which
// would end a long session, and no redirects.
func (c hubClient) streamHTTP() *http.Client {
	return &http.Client{CheckRedirect: c.http.CheckRedirect}
}

// socketURL turns the hub's http(s) URL into its ws(s) URL.
func socketURL(hub string) string {
	if rest, ok := strings.CutPrefix(hub, "https://"); ok {
		return "wss://" + rest
	}
	return "ws://" + strings.TrimPrefix(hub, "http://")
}

// bridgeStream copies stdin to the socket and the socket to stdout. The end of
// standard input is ssh closing the connection, so either direction ending
// ends both.
func bridgeStream(ctx context.Context, socket *websocket.Conn, stdin io.Reader, stdout io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := websocket.NetConn(ctx, socket, websocket.MessageBinary)
	ended := make(chan error, 2)
	go func() {
		// Hidden behind a plain Reader so the copy uses the chunk size
		// rather than a reader's own WriteTo.
		_, err := io.CopyBuffer(stream, struct{ io.Reader }{stdin}, make([]byte, streamChunk))
		ended <- err
	}()
	go func() {
		_, err := io.Copy(stdout, stream)
		ended <- err
	}()
	var err error
	select {
	case err = <-ended:
	case <-ctx.Done():
		err = ctx.Err()
	}
	_ = socket.Close(websocket.StatusNormalClosure, "")
	if err == nil || websocket.CloseStatus(err) != -1 || errors.Is(err, io.EOF) {
		return nil
	}
	// ssh ends its ProxyCommand with a signal when the session is over, so a
	// cancelled context is the ordinary end of a connection and not an error
	// to print into the session's terminal.
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("SSH stream ended: %w", err)
}

// connectRefusal is the one-line message for a hub's refusal to connect.
func connectRefusal(topicID string, err error) error {
	var refused *HubError
	if !errors.As(err, &refused) {
		return err
	}
	switch refused.Status {
	case http.StatusUnauthorized:
		return errors.New("the hub login has expired or was closed: run distributed-claude-desktop login")
	case http.StatusNotFound:
		return fmt.Errorf("the hub has no topic %s", topicID)
	case http.StatusConflict:
		return fmt.Errorf("topic %s is not running: start it in the hub", topicID)
	case http.StatusServiceUnavailable:
		return fmt.Errorf("the node of topic %s is not connected to the hub", topicID)
	case http.StatusFailedDependency:
		return fmt.Errorf("the sandbox image of topic %s cannot run the SSH server: %s", topicID, imageDefect(topicID, refused.Message))
	case http.StatusBadGateway:
		if cause, ok := heldPort(refused.Message); ok {
			return fmt.Errorf("the SSH server of topic %s cannot start: %s", topicID, cause)
		}
	}
	return fmt.Errorf("connect to topic %s: %w", topicID, err)
}

// imageDefect is the cause in hubd's 424 message: an image without sshd, or
// with a login user locked for SSH. hubd passes the node's refusal through as
// "start the guest sshd in topic <id>: node returned HTTP 424: <node body>",
// and the node body is a protocol.ErrorResponse that names the cause after
// "start guest sshd in topic <id>: ". A message in another shape is answered
// whole, so the operator still reads the hub's cause.
func imageDefect(topicID, message string) string {
	if message == "" {
		return "the hub named no cause"
	}
	cause, ok := nodeMessage(message)
	if !ok {
		return message
	}
	return strings.TrimPrefix(cause, "start guest sshd in topic "+topicID+": ")
}

// sshdListenCause starts the node's message for a guest sshd that cannot
// listen on its port, held by another process in the sandbox.
const sshdListenCause = "sshd cannot listen on "

// heldPort is the node's cause in hubd's 502 message when the guest sshd
// cannot listen on its port: hubd answers "start the guest sshd in topic
// <id>: node returned HTTP 500: <node body>", whose error ends in the ensure
// script's "sshd cannot listen on <address>: ...". ok is false for any other
// message.
func heldPort(message string) (string, bool) {
	cause, ok := nodeMessage(message)
	if !ok {
		return "", false
	}
	_, held, found := strings.Cut(cause, sshdListenCause)
	if !found {
		return "", false
	}
	return sshdListenCause + held, true
}

// nodeMessage is the node's error inside a hubd message that passes a node
// refusal through as "...: node returned HTTP <status>: <node body>", with
// the body a protocol.ErrorResponse. ok is false for any other shape.
func nodeMessage(message string) (string, bool) {
	_, rest, ok := strings.Cut(message, "node returned HTTP ")
	if !ok {
		return "", false
	}
	_, nodeBody, ok := strings.Cut(rest, ": ")
	if !ok {
		return "", false
	}
	var problem protocol.ErrorResponse
	if err := json.Unmarshal([]byte(nodeBody), &problem); err != nil || problem.Error == "" {
		return "", false
	}
	return problem.Error, true
}

// recordAccess writes the topic's host keys into known_hosts, replacing its
// earlier lines, and caches its login user.
func recordAccess(paths Paths, alias, topicID string, access protocol.GuestSSHDAccess) error {
	// Caller validation: the user becomes a User line of ssh_config.
	if !userPattern.MatchString(access.User) {
		return fmt.Errorf("the hub named %q as the login user of topic %s, which is not a valid user name", access.User, topicID)
	}
	for _, key := range access.HostKeys {
		// Caller validation: each key becomes a known_hosts line after the
		// alias. Only a bare "type base64" key, as it encodes again, is
		// written: a marker such as @cert-authority, options, a second key
		// or a line break would change what the line means.
		parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key))
		if err != nil || strings.TrimSpace(string(ssh.MarshalAuthorizedKey(parsed))) != key {
			return fmt.Errorf("the hub sent a host key for topic %s that is not one public key", topicID)
		}
	}
	if len(access.HostKeys) == 0 {
		return fmt.Errorf("the hub sent no host key for topic %s", topicID)
	}
	err := withStateLock(paths, func() error {
		current, err := os.ReadFile(paths.KnownHosts())
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("read %s: %w", paths.KnownHosts(), err)
		}
		updated := replaceKnownHosts(string(current), alias, knownHostsLines(alias, access.HostKeys))
		if _, err := writeIfChanged(paths.KnownHosts(), []byte(updated), 0o600); err != nil {
			return err
		}
		users, err := loadUsers(paths)
		if err != nil {
			return err
		}
		if users[topicID] == access.User {
			return nil
		}
		users[topicID] = access.User
		return writeJSON(paths.Users(), users)
	})
	if _, statErr := os.Stat(paths.State); err != nil && errors.Is(statErr, fs.ErrNotExist) {
		// A logout removed the state directory after this connect read the
		// login.
		return ErrNotLoggedIn
	}
	return err
}
