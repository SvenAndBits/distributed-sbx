// Package sshproof provides shared real-service fixtures for SSH integration
// tests. It is imported only by tests; production daemons do not depend on it.
package sshproof

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sharedir"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const (
	Timeout       = 30 * time.Second
	eventCapacity = 128
)

type Hub struct {
	Store       *store.Store
	API         *api.API
	Nodes       *nodes.Registry
	Server      *httptest.Server
	Connections chan nodes.Connected
	Progress    chan protocol.LifecycleProgressReport
	SSHReady    chan string
	SSHFailed   chan string
	Denials     chan protocol.TopicDenials
	token       string
}

func NewHub(t *testing.T) *Hub {
	return NewHubWithClock(t, time.Now, time.Now)
}

// NewHubWithClock keeps approval expiry deterministic without replacing any
// network, authentication, encryption or database dependency.
func NewHubWithClock(t *testing.T, now, apiNow func() time.Time) *Hub {
	t.Helper()
	dek, err := crypt.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := crypt.NewCipher(dek)
	if err != nil {
		t.Fatal(err)
	}
	// Each proof owns its database and clock.
	db := storetest.Open(t, storetest.WithCipher(cipher), storetest.WithClock(now))
	way, err := auth.New(db, auth.Config{Origins: []string{"http://localhost:5173"}})
	if err != nil {
		t.Fatal(err)
	}
	token, err := db.CreateOperatorSession(t.Context(), auth.SessionLifetime)
	if err != nil {
		t.Fatal(err)
	}
	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)
	h := &Hub{Store: db, Nodes: registry, token: token, Connections: make(chan nodes.Connected, eventCapacity), Progress: make(chan protocol.LifecycleProgressReport, eventCapacity), SSHReady: make(chan string, eventCapacity), SSHFailed: make(chan string, eventCapacity)}
	h.Denials = make(chan protocol.TopicDenials, eventCapacity)
	// The image repository the create path asks for versions, and the
	// credential that opens it. Both are this fixture's own: nothing here
	// reaches ghcr.io, and the proof boots the locally loaded archive its
	// project names.
	_, origins := serveRegistry(t)
	host, _, _ := strings.Cut(protocol.SandboxImageRepository, "/")
	if _, err := db.SetRegistryCredential(
		t.Context(), host, fixtureRegistryUser, fixtureRegistryToken,
	); err != nil {
		t.Fatal(err)
	}
	// A transport of its own for the hub's requests to the node: closing any
	// httptest.Server closes the idle connections of http.DefaultTransport.
	upstream := &http.Transport{}
	t.Cleanup(upstream.CloseIdleConnections)
	h.API = &api.API{Store: db, Auth: way, Nodes: registry, RegistryOrigins: origins, Client: &http.Client{Transport: upstream}, Now: apiNow}
	t.Cleanup(h.API.Stop)
	enroller := &nodes.Enroller{Store: db, Registry: registry, Reports: func(node nodes.Connected) http.Handler { return h.observe(t, h.API.ReportsForConnection(node)) }, OnDisconnect: h.API.CancelFleetConnection}
	enroller.OnConnect = func(connected nodes.Connected, registered <-chan struct{}) <-chan struct{} {
		ready := h.API.NodeConnected(connected, registered)
		go func() {
			select {
			case <-ready:
				select {
				case h.Connections <- connected:
				case <-t.Context().Done():
				}
			case <-t.Context().Done():
			}
		}()
		return ready
	}
	mux := http.NewServeMux()
	mux.Handle(nodes.Path, enroller)
	mux.Handle("/", h.API.Handler())
	h.Server = httptest.NewServer(mux)
	t.Cleanup(h.Server.Close)
	return h
}

// observe records only acknowledged lifecycle/notice metadata. Requests and
// responses still pass through the real authentication, registry and API code.
// Agent payloads, signatures and key imports are never captured here.
func (h *Hub) observe(t *testing.T, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observed := r.URL.Path == "/topic-lifecycle-reports" || r.URL.Path == "/notices" || r.URL.Path == "/topic-denials"
		if !observed {
			handler.ServeHTTP(w, r)
			return
		}
		const metadataLimit = 1 << 20
		body, err := io.ReadAll(io.LimitReader(r.Body, metadataLimit+1))
		if err != nil || len(body) > metadataLimit {
			http.Error(w, "invalid fixture metadata", http.StatusBadRequest)
			return
		}
		if err := r.Body.Close(); err != nil {
			t.Error(err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		status := &responseStatus{ResponseWriter: w, code: http.StatusOK}
		handler.ServeHTTP(status, r)
		if status.code < 200 || status.code >= 300 {
			return
		}
		switch r.URL.Path {
		case "/topic-denials":
			var report protocol.TopicDenials
			if err := json.Unmarshal(body, &report); err != nil {
				t.Error(err)
				return
			}
			select {
			case h.Denials <- report:
			case <-r.Context().Done():
			}
		case "/topic-lifecycle-reports":
			var report protocol.LifecycleProgressReport
			if err := json.Unmarshal(body, &report); err != nil {
				t.Error(err)
				return
			}
			if report.Status != protocol.OperationSucceeded && report.Status != protocol.OperationFailed {
				return
			}
			select {
			case h.Progress <- report:
			case <-r.Context().Done():
			}
		case "/notices":
			var notice protocol.Notice
			if err := json.Unmarshal(body, &notice); err != nil {
				t.Error(err)
				return
			}
			if notice.Source == "ssh-agent" && notice.Key == "unavailable" {
				events := h.SSHReady
				if !notice.Cleared {
					events = h.SSHFailed
				}
				select {
				case events <- notice.TopicID:
				case <-r.Context().Done():
				}
			}
		}
	})
}

type responseStatus struct {
	http.ResponseWriter
	code int
}

func (w *responseStatus) WriteHeader(code int) { w.code = code; w.ResponseWriter.WriteHeader(code) }

func (h *Hub) Request(t *testing.T, ctx context.Context, method, route string, body []byte, want int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, h.Server.URL+route, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	response, err := h.Server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	// In particular, never print an import request or its private key on failure.
	if response.StatusCode != want {
		t.Fatalf("%s %s returned %d, want %d", method, route, response.StatusCode, want)
	}
	return data
}

func (h *Hub) Snapshot(t *testing.T) sshkeys.Snapshot {
	t.Helper()
	snapshot, err := h.Store.SSHSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func (h *Hub) Import(t *testing.T, private []byte, label string) sshkeys.Key {
	t.Helper()
	before := h.Snapshot(t)
	body, err := json.Marshal(struct {
		Revision   uint64 `json:"revision"`
		Label      string `json:"label"`
		PrivateKey string `json:"privateKey"`
	}{before.Revision, label, string(private)})
	if err != nil {
		t.Fatal(err)
	}
	h.Request(t, t.Context(), http.MethodPost, "/api/settings/ssh/keys", body, http.StatusNoContent)
	after := h.Snapshot(t)
	if len(after.Keys) != len(before.Keys)+1 {
		t.Fatal("real key import did not add one identity")
	}
	for _, key := range after.Keys {
		found := false
		for _, previous := range before.Keys {
			if previous.ID == key.ID {
				found = true
			}
		}
		if !found {
			return key
		}
	}
	t.Fatal("import returned no new immutable identity")
	return sshkeys.Key{}
}

func (h *Hub) Settings(t *testing.T, settings sshkeys.Settings) sshkeys.Snapshot {
	t.Helper()
	body, err := json.Marshal(struct {
		Revision uint64           `json:"revision"`
		Settings sshkeys.Settings `json:"settings"`
	}{h.Snapshot(t).Revision, settings})
	if err != nil {
		t.Fatal(err)
	}
	h.Request(t, t.Context(), http.MethodPut, "/api/settings/ssh", body, http.StatusNoContent)
	return h.Snapshot(t)
}

func (h *Hub) DeleteKey(t *testing.T, id string) {
	t.Helper()
	body, err := json.Marshal(struct {
		Revision uint64 `json:"revision"`
	}{h.Snapshot(t).Revision})
	if err != nil {
		t.Fatal(err)
	}
	h.Request(t, t.Context(), http.MethodDelete, "/api/settings/ssh/keys/"+id, body, http.StatusNoContent)
}

func (h *Hub) EnrollmentToken(t *testing.T, ctx context.Context) string {
	t.Helper()
	var issued store.IssuedToken
	if err := json.Unmarshal(h.Request(t, ctx, http.MethodPost, "/api/enrollment-tokens", []byte(`{}`), http.StatusCreated), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.Token == "" {
		t.Fatal("hub issued no enrollment token")
	}
	return issued.Token
}

// ConnectControl enrolls a real link. Only the unused node target is empty;
// cryptography, SSH policy and the reverse-tunnel caller identity are genuine.
func (h *Hub) ConnectControl(t *testing.T, ctx context.Context) (*hublink.Control, string) {
	t.Helper()
	up := &tunnel.Uplink{}
	target := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(target.Close)
	ready := make(chan struct{}, 1)
	link := &hublink.Link{
		Hub: "ws" + h.Server.URL[len("http"):] + nodes.Path, Target: target.Listener.Addr().String(), Token: h.EnrollmentToken(t, ctx), CredentialPath: filepath.Join(t.TempDir(), "credentials.json"), Uplink: up,
		Describe: protocol.EnrollRequest{Name: "SSH transport proof", InstanceID: "ssh-proof-instance", Token: "node-proof-token", Platform: runtime.GOOS + "/" + runtime.GOARCH, Version: "test"},
		Ready: func(context.Context) {
			select {
			case ready <- struct{}{}:
			default:
			}
		},
	}
	life, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := link.Run(life); err != nil && life.Err() == nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { stop(); <-done })
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	credentials, err := hublink.LoadCredentials(link.CredentialPath)
	if err != nil || credentials.NodeID == "" {
		t.Fatal("link did not persist its enrolled identity")
	}
	// Finish the real enroller's initial empty reconciliation/drain before the
	// host-only transport fixture creates its manually owned lifecycle record.
	select {
	case connected := <-h.Connections:
		if connected.Record.ID != credentials.NodeID {
			t.Fatal("enrollment reconciled another node")
		}
	case <-ctx.Done():
		t.Fatal("initial enrollment reconciliation did not finish")
	}
	return hublink.NewControl(up), credentials.NodeID
}

func Root(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("SSH integration tests require this repository checkout")
		}
		dir = parent
	}
}

func RequireEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required by the remote SSH proof; no skip or substitute is permitted", name)
	}
	return value
}

func ShellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

// Keys supplied to the hub import endpoint never become daemon/helper process
// environment. A fixture's host Git PAT is added separately where it is needed.
// Keep the artifact locations supplied by Make; the production fixture validates
// the checkout's guest image and plugin files before launching its child node.
// Runtime.Use's MICROSANDBOX_FFI_PATH, MSB_PATH and MSB_LIBKRUNFW_PATH, the
// isolated DISTRIBUTED_DATA_DIR, and native tool PATH are ordinary inherited
// variables.
func processEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "DISTRIBUTED_") {
			switch key {
			case setup.RuntimeDirEnv, setup.DataDirEnv, "DISTRIBUTED_GUEST_IMAGE", sharedir.Env:
			default:
				// Only public artifact paths cross this boundary, never credentials.
				continue
			}
		}
		if key == "GIT_CONFIG_COUNT" || strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_") {
			continue
		}
		env = append(env, entry)
	}
	return env
}
