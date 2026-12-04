package api_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The guest sshd routes, with a loopback node standing in for the node's own:
// its ensure route answers per topic, and its stream route echoes binary
// messages, as the guest's sshd would answer bytes.

const (
	sshdTopic       = "tpc_0123456789abcdef"
	sshdNotReady    = "tpc_00000000000000aa"
	sshdMissing     = "tpc_00000000000000bb"
	sshdOfflineNode = "tpc_00000000000000cc"
	sshdLocked      = "tpc_00000000000000dd"
)

// sshdKeys are the helper's Ed25519 key, as the header carries it (with a
// comment) and as the node is sent it, and an RSA key the routes refuse.
func sshdKeys(t *testing.T) (helper, bare, rsaKey string) {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edKey, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	bare = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(edKey)))
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaPublic, err := ssh.NewPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return bare + " helper@laptop", bare, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(rsaPublic)))
}

// sshdNode is a node's guest sshd routes, recording the ensure commands.
type sshdNode struct {
	mu      sync.Mutex
	ensured []protocol.GuestSSHDEnsureCommand
	streams int
}

func (f *sshdNode) commands() []protocol.GuestSSHDEnsureCommand {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]protocol.GuestSSHDEnsureCommand(nil), f.ensured...)
}

func (f *sshdNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sshd"):
		var command protocol.GuestSSHDEnsureCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.ensured = append(f.ensured, command)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch command.TopicID {
		case sshdNotReady:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Error: "the sandbox for this topic is not ready"})
		case sshdMissing:
			w.WriteHeader(http.StatusFailedDependency)
			_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Error: "sandbox image has no sshd; install openssh-server in the image"})
		case sshdLocked:
			w.WriteHeader(http.StatusFailedDependency)
			_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Error: sshdLockedMessage})
		default:
			_ = json.NewEncoder(w).Encode(protocol.GuestSSHDAccess{User: "agent", HostKeys: []string{"ssh-ed25519 AAAAhost"}})
		}
	case r.Method == http.MethodGet && r.URL.Path == "/topics/"+sshdTopic+"/sshd/stream":
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		f.mu.Lock()
		f.streams++
		f.mu.Unlock()
		stream := websocket.NetConn(r.Context(), conn, websocket.MessageBinary)
		_, _ = io.Copy(stream, stream)
	default:
		_, _ = w.Write([]byte("[]"))
	}
}

// sshdHub is a hub with the topics the tests address: one on a connected
// node with an armed relay, the refusing ones on the same node, and one on a
// node that is not connected.
func sshdHub(t *testing.T) (*hub, *sshdNode) {
	t.Helper()
	h := newHub(t, "")
	fake := &sshdNode{}
	connected := h.online("sshd host", fake)
	offline := h.enroll("offline host")
	ctx := t.Context()
	now := time.Now().UTC()
	created, err := h.store.CreateTopicLifecycle(ctx, store.Topic{
		ID: sshdTopic, NodeID: connected.record.ID, Name: "sshd", ProjectID: h.projectID(t, "acme/widgets"),
		Repo: "acme/widgets", Dir: "/work/widgets", NameSource: store.NameDefault,
	}, "opn_sshd", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	command := protocol.LifecycleCommand{
		TopicID: sshdTopic, OperationID: created.Op.ID, Generation: 1, Kind: protocol.OperationPrepare,
		Relay:       &protocol.RelayAuthority{Scheme: "https", Authority: "relay.example:31000"},
		RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}},
	}
	if _, err := h.store.PinLifecycleCommand(ctx, command, []protocol.RelayLeaseDeclaration{{Key: "app", Subdomain: "app", Port: 3000, Env: []string{"PUBLIC_URL"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.ApplyLifecycleProgress(ctx, sshdTopic, lifecycle.Progress{
		OperationID: created.Op.ID, Generation: 1, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded,
		RelayLeafExpiresAt: store.Stamp(now.Add(90 * 24 * time.Hour)),
	}, "daemon"); err != nil {
		t.Fatal(err)
	}
	for id, nodeID := range map[string]string{sshdNotReady: connected.record.ID, sshdMissing: connected.record.ID, sshdLocked: connected.record.ID, sshdOfflineNode: offline.ID} {
		if _, err := createTestTopic(ctx, h.store, store.Topic{ID: id, NodeID: nodeID, Name: id, NameSource: store.NameUser, CreatedAt: store.Stamp(at(0))}); err != nil {
			t.Fatal(err)
		}
	}
	return h, fake
}

// sshdRequest is a request as the local helper sends it: the bearer in the
// Authorization header, the key in its header, no Origin.
func (h *hub) sshdRequest(path string, header http.Header) *http.Response {
	h.t.Helper()
	request, err := http.NewRequestWithContext(h.t.Context(), http.MethodGet, h.url+path, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	request.Header = header
	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func (h *hub) helperHeader(key string) http.Header {
	return http.Header{"Authorization": {"Bearer " + h.token}, protocol.GuestSSHDKeyHeader: {key}}
}

func (h *hub) sshdStream(topic string, header http.Header) (*websocket.Conn, *http.Response, error) {
	h.t.Helper()
	//nolint:bodyclose // an upgraded dial leaves no body; a refused one is closed by the response cleanup below
	conn, response, err := websocket.Dial(h.t.Context(), "ws"+strings.TrimPrefix(h.url, "http")+"/api/topics/"+topic+"/sshd/stream", &websocket.DialOptions{HTTPHeader: header})
	if response != nil && response.Body != nil {
		h.t.Cleanup(func() { _ = response.Body.Close() })
	}
	return conn, response, err //nolint:wrapcheck // a test reads the status out of it
}

// The helper's request starts the topic's sshd with its key and the topic's
// relay environment, and bytes echo through the bearer WebSocket.
func TestAGuestSSHDStreamCarriesBytesForTheBearerHelper(t *testing.T) {
	t.Parallel()
	h, fake := sshdHub(t)
	helper, bare, _ := sshdKeys(t)

	response := h.sshdRequest("/api/topics/"+sshdTopic+"/sshd", h.helperHeader(helper))
	var access protocol.GuestSSHDAccess
	if err := json.NewDecoder(response.Body).Decode(&access); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || access.User != "agent" || len(access.HostKeys) != 1 {
		t.Fatalf("access = %d %+v", response.StatusCode, access)
	}
	sent := fake.commands()
	if len(sent) != 1 || sent[0].TopicID != sshdTopic || sent[0].AuthorizedKey != bare {
		t.Fatalf("the node was sent %+v, want the topic and the bare key", sent)
	}
	if sent[0].GuestEnv["PUBLIC_URL"] == "" || sent[0].GuestEnv["SSL_CERT_FILE"] == "" {
		t.Fatalf("the node was sent guest environment %v, want the topic's relay environment", sent[0].GuestEnv)
	}

	conn, _, err := h.sshdStream(sshdTopic, h.helperHeader(helper))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	if got := len(fake.commands()); got != 2 {
		t.Fatalf("the stream sent %d ensure commands in all, want the stream's own second one", got)
	}
	payload := []byte("SSH-2.0-OpenSSH_9.9\r\n\x00\x01\x02")
	if err := conn.Write(t.Context(), websocket.MessageBinary, payload); err != nil {
		t.Fatal(err)
	}
	kind, data, err := conn.Read(t.Context())
	if err != nil || kind != websocket.MessageBinary || string(data) != string(payload) {
		t.Fatalf("echo %v %q: %v", kind, data, err)
	}
}

// A cookie-only session, a request with an Origin, and a malformed or non-
// Ed25519 key are refused before the node is asked anything.
func TestTheGuestSSHDRoutesRefuseBrowsersCookiesAndBadKeys(t *testing.T) {
	t.Parallel()
	h, fake := sshdHub(t)
	helper, _, rsaKey := sshdKeys(t)
	cookie := http.Header{"Cookie": {"__Host-distributed_session=" + h.token}, protocol.GuestSSHDKeyHeader: {helper}}
	withOrigin := h.helperHeader(helper)
	// Precondition: the gate itself accepts the cookie alone.
	if got := h.sshdRequest("/api/topics/"+sshdTopic+"/terminals", cookie).StatusCode; got != http.StatusOK {
		t.Fatalf("a cookie-only request to a gated route: status %d, want 200", got)
	}
	withOrigin.Set("Origin", appOrigin)
	for _, path := range []string{"/api/topics/" + sshdTopic + "/sshd", "/api/topics/" + sshdTopic + "/sshd/stream"} {
		for name, tc := range map[string]struct {
			header http.Header
			want   int
		}{
			"cookie only": {cookie, http.StatusUnauthorized},
			"origin":      {withOrigin, http.StatusForbidden},
			"no key":      {http.Header{"Authorization": {"Bearer " + h.token}}, http.StatusBadRequest},
			"two keys":    {http.Header{"Authorization": {"Bearer " + h.token}, protocol.GuestSSHDKeyHeader: {helper, helper}}, http.StatusBadRequest},
			"options":     {http.Header{"Authorization": {"Bearer " + h.token}, protocol.GuestSSHDKeyHeader: {`command="sh" ` + helper}}, http.StatusBadRequest},
			"rsa":         {http.Header{"Authorization": {"Bearer " + h.token}, protocol.GuestSSHDKeyHeader: {rsaKey}}, http.StatusBadRequest},
		} {
			if got := h.sshdRequest(path, tc.header).StatusCode; got != tc.want {
				t.Errorf("%s %s: status %d, want %d", path, name, got, tc.want)
			}
		}
	}
	if sent := fake.commands(); len(sent) != 0 {
		t.Fatalf("refused requests reached the node: %+v", sent)
	}
}

// sshdLockedMessage is the node's refusal for an image whose login user is
// locked for SSH login.
const sshdLockedMessage = "start guest sshd in topic " + sshdLocked + ": the image's login user agent is locked for SSH login; rebuild the image from distributed-sandbox 3.0.0 or run usermod -p '*' agent in its Dockerfile"

// Unknown topic, node offline, sandbox not ready, an image without sshd and an
// image with a locked login user are distinct statuses, on both routes and
// before any WebSocket opens; the two image defects share 424 and the body
// names which.
func TestTheGuestSSHDRoutesRefuseWithDistinctStatuses(t *testing.T) {
	t.Parallel()
	h, fake := sshdHub(t)
	helper, _, _ := sshdKeys(t)
	for topic, want := range map[string]int{
		"tpc_ffffffffffffffff": http.StatusNotFound,
		sshdOfflineNode:        http.StatusServiceUnavailable,
		sshdNotReady:           http.StatusConflict,
		sshdMissing:            http.StatusFailedDependency,
		sshdLocked:             http.StatusFailedDependency,
	} {
		if got := h.sshdRequest("/api/topics/"+topic+"/sshd", h.helperHeader(helper)).StatusCode; got != want {
			t.Errorf("access %s: status %d, want %d", topic, got, want)
		}
		_, response, err := h.sshdStream(topic, h.helperHeader(helper))
		if err == nil || response == nil || response.StatusCode != want {
			t.Errorf("stream %s: %v %v, want status %d", topic, response, err, want)
		}
	}
	for topic, cause := range map[string]string{sshdMissing: "sandbox image has no sshd", sshdLocked: "usermod -p '*' agent"} {
		var problem protocol.ErrorResponse
		response := h.sshdRequest("/api/topics/"+topic+"/sshd", h.helperHeader(helper))
		if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(problem.Error, cause) {
			t.Errorf("access %s: body %q does not name the cause %q", topic, problem.Error, cause)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.streams != 0 {
		t.Fatalf("a refused request opened %d node streams", fake.streams)
	}
}

// The generic node proxy does not reach the node's sshd routes.
func TestTheNodeProxyRefusesTheGuestSSHDRoutes(t *testing.T) {
	t.Parallel()
	h, fake := sshdHub(t)
	node := h.fleet.List()
	for _, connected := range node {
		for _, path := range []string{
			"/api/nodes/" + connected.Record.ID + "/topics/" + sshdTopic + "/sshd",
			"/api/nodes/" + connected.Record.ID + "/topics/" + sshdTopic + "/sshd/stream",
			"/api/nodes/" + connected.Record.ID + "/topics/" + sshdTopic + "/./sshd",
		} {
			h.call(http.MethodPost, path, map[string]string{"topicId": sshdTopic}, http.StatusNotFound, nil)
			h.call(http.MethodGet, path, nil, http.StatusNotFound, nil)
		}
	}
	if sent := fake.commands(); len(sent) != 0 {
		t.Fatalf("the proxy reached the node: %+v", sent)
	}
}
