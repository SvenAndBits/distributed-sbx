package claudedesktop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// hubTimeout bounds one request to the hub that is not a stream.
const hubTimeout = 30 * time.Second

// hubAnswerMost bounds an answer read from the hub; the overview of a large
// fleet is the largest.
const hubAnswerMost = 16 << 20

// Credentials are the helper's hub login, stored in credentials.json.
type Credentials struct {
	// Hub is the hub's URL, without a trailing slash.
	Hub string `json:"hub"`
	// Token is the operator session's bearer token.
	Token string `json:"token"`
	// Expires is when the hub ends the session.
	Expires time.Time `json:"expires"`
}

// LoadCredentials reads the login; a missing file reports fs.ErrNotExist.
func LoadCredentials(paths Paths) (Credentials, error) {
	return loadCredentialsFile(paths.Credentials())
}

func loadCredentialsFile(path string) (Credentials, error) {
	var creds Credentials
	if err := readJSON(path, &creds); err != nil {
		return Credentials{}, err
	}
	// Disk integrity: a file without a hub or token is not a login.
	if creds.Hub == "" || creds.Token == "" {
		return Credentials{}, fmt.Errorf("%s holds no hub login", path)
	}
	return creds, nil
}

// ErrNotLoggedIn is a helper without a hub login.
var ErrNotLoggedIn = errors.New("not logged in: run distributed-claude-desktop login --hub <url>")

// loadLogin reads the login, naming a missing one ErrNotLoggedIn.
func loadLogin(paths Paths) (Credentials, error) {
	creds, err := LoadCredentials(paths)
	if errors.Is(err, fs.ErrNotExist) {
		return Credentials{}, ErrNotLoggedIn
	}
	return creds, err
}

// HubURL checks and normalises a hub URL: https, or http to a loopback host;
// a host, no query, no credentials, no trailing slash.
func HubURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("the hub URL must be an http or https URL without credentials or query, not %q", raw)
	}
	// Caller validation: login sends the hub password, and sync and connect
	// send the session's bearer, which opens a shell in every sandbox. Over
	// http to another machine both cross the network unencrypted; on
	// loopback they stay on this machine.
	if parsed.Scheme == "http" && !loopbackHost(parsed.Hostname()) {
		return "", fmt.Errorf("the hub URL must use https unless the hub is on this machine (localhost, *.localhost, 127.0.0.0/8 or ::1), not %q", raw)
	}
	parsed.Host = strings.ToLower(parsed.Host)
	return strings.TrimSuffix(parsed.String(), "/"), nil
}

// loopbackHost is whether host names this machine over loopback: localhost,
// a name below .localhost, an address in 127.0.0.0/8, or ::1. The doctor's
// loopback (doctor/checks.go) applies the same rule to the app's hub
// profiles; the doctor does not import this package.
func loopbackHost(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.IsLoopback()
}

// HubID is a short, stable identifier of a hub, from its URL. It separates
// the aliases and entry ids of two hubs (IDL 0110).
func HubID(hub string) string {
	sum := sha256.Sum256([]byte(hub))
	return hex.EncodeToString(sum[:4])
}

// HubError is a hub's refusal: its status and its message.
type HubError struct {
	Status  int
	Message string
}

func (e *HubError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the hub answered HTTP %d", e.Status)
	}
	return fmt.Sprintf("the hub answered HTTP %d: %s", e.Status, e.Message)
}

// IsUnauthorized is whether err is the hub refusing the login.
func IsUnauthorized(err error) bool {
	var refused *HubError
	return errors.As(err, &refused) && refused.Status == http.StatusUnauthorized
}

// hubClient calls one hub. The helper sends no Origin header: hubd's SSH
// routes refuse any request that carries one.
type hubClient struct {
	hub   string
	token string
	http  *http.Client
}

func newHubClient(hub, token string) hubClient {
	return hubClient{hub: hub, token: token, http: &http.Client{
		Timeout: hubTimeout,
		// A redirect would carry the bearer somewhere the operator did not
		// name.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// do sends one request and decodes a 2xx JSON answer into answer.
func (c hubClient) do(ctx context.Context, method, path string, body any, header http.Header, answer any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the request to %s: %w", path, err)
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.hub+path, reader)
	if err != nil {
		return fmt.Errorf("build the request to %s: %w", path, err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("reach the hub at %s: %w", c.hub, err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, hubAnswerMost+1))
	if err != nil {
		return fmt.Errorf("read the hub's answer to %s: %w", path, err)
	}
	if len(data) > hubAnswerMost {
		return fmt.Errorf("the hub's answer to %s exceeds %d bytes", path, hubAnswerMost)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return refusal(response.StatusCode, data)
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return fmt.Errorf("read the hub's answer to %s: %w", path, err)
	}
	return nil
}

// refusal reads hubd's {"error": "..."} body into a HubError.
func refusal(status int, body []byte) *HubError {
	var problem struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &problem) // a body that is not hubd's problem leaves the status alone
	return &HubError{Status: status, Message: problem.Error}
}

// session is hubd's answer to POST /api/auth/password.
type session struct {
	Token     string `json:"token"`
	ExpiresIn int    `json:"expiresIn"`
}

// logIn opens an operator session with the hub password.
func (c hubClient) logIn(ctx context.Context, password string, now time.Time) (Credentials, error) {
	var opened session
	if err := c.do(ctx, http.MethodPost, "/api/auth/password", map[string]string{"password": password}, nil, &opened); err != nil {
		if IsUnauthorized(err) {
			return Credentials{}, errors.New("the hub refused the password")
		}
		return Credentials{}, err
	}
	if opened.Token == "" || opened.ExpiresIn <= 0 {
		return Credentials{}, errors.New("the hub accepted the password and issued no session")
	}
	return Credentials{Hub: c.hub, Token: opened.Token, Expires: now.Add(time.Duration(opened.ExpiresIn) * time.Second).UTC()}, nil
}

// logOut closes the operator session.
func (c hubClient) logOut(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/auth/logout", struct{}{}, nil, nil)
}

// Topic is a hub topic as the helper lists it.
type Topic struct {
	ID        string
	Name      string
	CreatedAt time.Time
}

// overview is the part of GET /api/overview the helper reads.
type overview struct {
	Topics []struct {
		Topic protocol.Topic `json:"topic"`
	} `json:"topics"`
}

// topics lists every topic of the hub, archived and stopped ones included.
func (c hubClient) topics(ctx context.Context) ([]Topic, error) {
	var page overview
	if err := c.do(ctx, http.MethodGet, "/api/overview", nil, nil, &page); err != nil {
		return nil, err
	}
	topics := make([]Topic, 0, len(page.Topics))
	for _, view := range page.Topics {
		topics = append(topics, Topic{ID: view.Topic.ID, Name: view.Topic.Name, CreatedAt: view.Topic.CreatedAt})
	}
	return topics, nil
}

// sshdPath is the hub's route for a topic's guest sshd.
func sshdPath(topicID string) string {
	return "/api/topics/" + url.PathEscape(topicID) + "/sshd"
}

// sshdAccess asks the hub to start the topic's guest sshd and authorise
// publicKey, and answers the login user and host keys.
func (c hubClient) sshdAccess(ctx context.Context, topicID, publicKey string) (protocol.GuestSSHDAccess, error) {
	var access protocol.GuestSSHDAccess
	err := c.do(ctx, http.MethodGet, sshdPath(topicID), nil, http.Header{protocol.GuestSSHDKeyHeader: {publicKey}}, &access)
	return access, err
}
