package claudedesktop

import (
	"bytes"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const testPassword = "correct horse battery staple"

// testHub is hubd's real API on a loopback socket, with a real store and the
// operator password set.
type testHub struct {
	t     *testing.T
	store *store.Store
	url   string
	node  string
	mu    sync.Mutex
	count map[string]int
	// held, when set, receives the next overview's answer, computed by the
	// hub, before it is sent; the answer goes out when release is closed.
	held    chan struct{}
	release chan struct{}
}

// holdOverview holds the answer to the next overview request: arrived is
// closed once the hub has computed it, and release sends it.
func (h *testHub) holdOverview() (arrived <-chan struct{}, release func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	held, send := make(chan struct{}), make(chan struct{})
	h.held, h.release = held, send
	return held, sync.OnceFunc(func() { close(send) })
}

func newTestHub(t *testing.T) *testHub {
	t.Helper()
	db := storetest.Open(t)
	hash, err := auth.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOperatorPassword(t.Context(), hash); err != nil {
		t.Fatal(err)
	}
	way, err := auth.New(db, auth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	hubAPI := &api.API{Store: db, Nodes: registry, Auth: way, Client: &http.Client{}, Logger: quiet}
	t.Cleanup(hubAPI.Stop)
	// An enrolled node that is not connected: the overview lists its topics
	// as away.
	issued, err := db.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := db.Enroll(t.Context(), issued.Token, protocol.EnrollRequest{Name: "desktop test node", Platform: "linux/amd64", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	h := &testHub{t: t, store: db, node: enrolled.Node.ID, count: map[string]int{}}
	handler := hubAPI.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.count[r.URL.Path]++
		held, release := h.held, h.release
		if r.URL.Path == "/api/overview" {
			h.held, h.release = nil, nil
		} else {
			held = nil
		}
		h.mu.Unlock()
		if held == nil {
			handler.ServeHTTP(w, r)
			return
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, r)
		close(held)
		<-release
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes()) // a failed write fails the syncer's request, which the test sees
	}))
	t.Cleanup(server.Close)
	h.url = server.URL
	return h
}

func (h *testHub) requests(path string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count[path]
}

// topic records a topic the way hubd records every topic.
func (h *testHub) topic(id, name string) {
	h.t.Helper()
	if _, err := h.store.CreateTopicLifecycle(h.t.Context(), store.Topic{
		ID: id, NodeID: h.node, Name: name, NameSource: store.NameUser,
	}, store.NewID("opn"), store.ExecutionProfile{}); err != nil {
		h.t.Fatal(err)
	}
}

// testPaths is a temporary home with the state directory below it.
func testPaths(t *testing.T) Paths {
	t.Helper()
	home := t.TempDir()
	return Paths{Home: home, State: filepath.Join(home, ".config", "distributed", "claude-desktop")}
}

// logBuffer is a slog destination tests can read while a syncer writes.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// hubSession opens an operator session in the hub's store.
func hubSession(t *testing.T, h *testHub) string {
	t.Helper()
	token, err := h.store.CreateOperatorSession(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func storeArchived(archived bool) store.TopicViewPatch {
	return store.TopicViewPatch{Archived: &archived}
}

func storeStopped(stopped bool) store.TopicViewPatch { return store.TopicViewPatch{Stopped: &stopped} }

// HubURL normalises a hub URL, and allows http only to a hub on this
// machine: login sends the hub password and every later request the bearer.
func TestHubURL(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://Hub.Example.com/":     "https://hub.example.com",
		"https://hub.example.com:8443": "https://hub.example.com:8443",
		"https://hub.example.com/sub/": "https://hub.example.com/sub",
		"http://localhost:7000":        "http://localhost:7000",
		"http://LOCALHOST:7000/":       "http://localhost:7000",
		"http://hub.localhost":         "http://hub.localhost",
		"http://127.0.0.1:7000":        "http://127.0.0.1:7000",
		"http://127.1.2.3":             "http://127.1.2.3",
		"http://[::1]:7000":            "http://[::1]:7000",
	} {
		got, err := HubURL(raw)
		if err != nil || got != want {
			t.Errorf("HubURL(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for raw, want := range map[string]string{
		"http://hub.lan":                  "must use https unless the hub is on this machine",
		"http://192.168.1.10:7000":        "must use https unless the hub is on this machine",
		"http://[fe80::1]":                "must use https unless the hub is on this machine",
		"http://localhost.example.com":    "must use https unless the hub is on this machine",
		"http://128.0.0.1":                "must use https unless the hub is on this machine",
		"ftp://hub.example.com":           "must be an http or https URL",
		"https://":                        "must be an http or https URL",
		"https://user:pw@hub.example.com": "must be an http or https URL",
		"https://hub.example.com/?a=b":    "must be an http or https URL",
		"https://hub.example.com/#x":      "must be an http or https URL",
		"hub.example.com":                 "must be an http or https URL",
	} {
		if got, err := HubURL(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("HubURL(%q) = %q, %v; want an error containing %q", raw, got, err, want)
		}
	}
}
