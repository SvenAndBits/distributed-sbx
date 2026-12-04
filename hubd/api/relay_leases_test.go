package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	daemon "github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const relayHost = "relay.example"

// newRelayHub is a hub with a relay host configured and its router in front,
// as main.go arranges them.
func newRelayHub(t *testing.T) *hub {
	t.Helper()

	return newHubOn(t, storetest.New(t), "", "", "", func(a *api.API, next http.Handler) http.Handler {
		a.PublicURL = "https://hub.example"
		a.AppOrigins = []string{"https://app.example"}
		a.Relay = &relay.Leases{
			Config: relay.Config{Host: relayHost, Scheme: "https"},
			Store:  a.Store, Nodes: a.Nodes,
			// One clock for the hub and its origins, so a test can be an hour
			// later without waiting an hour.
			Now: a.Now,
		}

		return a.Relay.Router(next)
	})
}

func TestRelayLeaseOperatorAPI(t *testing.T) {
	h := newHub(t, "")
	record := h.enroll("relay node")
	cleanupNode, err := daemon.New(daemon.Config{ID: record.ID, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	cleanupNode.UseLifecycleCustody(&daemon.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	t.Cleanup(func() {
		if err := cleanupNode.Close(); err != nil {
			t.Error(err)
		}
	})
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 1234}, 409, nil)
	// An explicit protocol fake: the API must pass the node's refusal through,
	// not authorize a port by consulting a hub-side inventory.
	n := h.connect(record, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/terminals" {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]protocol.Terminal{}); err != nil {
				t.Error(err)
			}
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/topic-cleanup" {
			var command protocol.CleanupCommand
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&command); err != nil {
				t.Error(err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if command.TopicID != "topic" || command.OperationID == "" || command.Generation != 1 {
				t.Errorf("unexpected cleanup manifest: %+v", command)
				http.Error(w, "unexpected cleanup manifest", http.StatusBadRequest)
				return
			}
			ack, err := cleanupNode.CleanupTopic(r.Context(), command)
			if err != nil {
				t.Error(err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(ack); err != nil {
				t.Error(err)
			}
			return
		}
		if preparedTopicFixture(t, w, r) {
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/relay-probe" {
			t.Errorf("unexpected relay fixture route: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		var asked protocol.RelayTarget
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Error(err)
			return
		}
		if asked.TopicID == "sandbox" {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":"the sandbox for this topic is not ready"}`))
			return
		}
		if asked.Port == 501 {
			w.WriteHeader(501)
			_, _ = w.Write([]byte(`{"error":"complete TCP inventory unavailable"}`))
			return
		}
		if asked.TopicID != "topic" || asked.PublicHost == "" {
			t.Errorf("node request: %+v", asked)
		}
		_, _ = w.Write([]byte(`{"scheme":"http"}`))
	}))
	h.api.Relay = &relay.Leases{Config: relay.Config{Host: "relay.example", Scheme: "https"}, Store: h.store, Nodes: h.fleet}
	t.Cleanup(func() { h.api.Relay.Close() })
	for _, topic := range []store.Topic{{ID: "topic", NodeID: n.record.ID}, {ID: "sandbox", NodeID: n.record.ID}} {
		if _, err := createTestTopic(t.Context(), h.store, topic); err != nil {
			t.Fatal(err)
		}
	}
	for _, route := range []struct{ method, path string }{{"POST", "/api/topics/topic/relay-leases"}, {"DELETE", "/api/relay-leases/unknown"}} {
		r, err := http.NewRequestWithContext(t.Context(), route.method, h.url+route.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := h.client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != 401 {
			t.Fatalf("unauthenticated %s: %d", route.path, response.StatusCode)
		}
	}
	for _, asked := range []relay.Request{{Port: 0}, {Port: 65536}, {Port: 1234, Scheme: "ftp"}} {
		h.call("POST", "/api/topics/topic/relay-leases", asked, 400, nil)
	}
	h.call("POST", "/api/topics/missing/relay-leases", relay.Request{Port: 1234}, 404, nil)
	var refusal map[string]string
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 501}, 501, &refusal)
	if refusal["error"] != "complete TCP inventory unavailable" {
		t.Fatal(refusal)
	}
	h.call("POST", "/api/topics/sandbox/relay-leases", relay.Request{Port: 1234}, 409, &refusal)
	if refusal["error"] != "the sandbox for this topic is not ready" {
		t.Fatal(refusal)
	}
	var result relay.Result
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 1234}, 201, &result)
	var reused relay.Result
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 1234}, 200, &reused)
	if result.LeaseID != reused.LeaseID {
		t.Fatal("API did not reuse lease")
	}
	assertEnded := func() {
		t.Helper()
		w := httptest.NewRecorder()
		h.api.Relay.Router(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", result.BootstrapURL, nil))
		if w.Code != 401 {
			t.Fatalf("ended bootstrap: %d", w.Code)
		}
	}
	h.call("DELETE", "/api/relay-leases/"+result.LeaseID, nil, 204, nil)
	assertEnded()
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 1234}, 201, &result)
	h.call("PUT", "/api/topic-views/"+n.record.ID+"/topic", map[string]bool{"archived": true}, 200, nil)
	assertEnded()
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 1234}, 409, nil)
	h.call("PUT", "/api/topic-views/"+n.record.ID+"/topic", map[string]bool{"archived": false}, 200, nil)
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 1234}, 201, &result)
	h.call("DELETE", "/api/topics/topic", nil, 204, nil)
	assertEnded()
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{ID: "topic", NodeID: n.record.ID}); err != nil {
		t.Fatal(err)
	}
	h.call("POST", "/api/topics/topic/relay-leases", relay.Request{Port: 1234}, 201, &result)
	h.call("DELETE", "/api/nodes/"+n.record.ID, nil, 204, nil)
	assertEnded()
}

func TestRelayResetInvalidatesOnlyRecreatedSandbox(t *testing.T) {
	for _, mode := range []string{"hard", "soft", "refused"} {
		t.Run(mode, func(t *testing.T) {
			h := newHub(t, "")
			catcher := &resetCatcher{}
			n := h.online("relay node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/relay-probe" {
					_ = json.NewEncoder(w).Encode(protocol.RelayProbeResult{Scheme: "http"})
					return
				}
				catcher.ServeHTTP(w, r)
			}))
			h.sandboxedTopicOn(n.record.ID, "top_vm", "sandboxed work")
			h.api.Relay = &relay.Leases{Config: relay.Config{Host: "relay.example", Scheme: "https"}, Store: h.store, Nodes: h.fleet}
			t.Cleanup(h.api.Relay.Close)
			result, status, err := h.api.Relay.Open(t.Context(), "top_vm", relay.Request{Port: 1234})
			if err != nil || status != http.StatusCreated {
				t.Fatalf("open relay: %d, %v", status, err)
			}
			resetMode, revision, resetStatus := mode, 2, http.StatusNoContent
			if mode == "refused" {
				resetMode, revision, resetStatus = "hard", 1, http.StatusConflict
			}
			h.call(http.MethodPost, "/api/topics/top_vm/reset", map[string]any{"mode": resetMode, "expectedRevision": revision}, resetStatus, nil)
			w := httptest.NewRecorder()
			h.api.Relay.Router(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, result.BootstrapURL, nil))
			want := http.StatusSeeOther
			if mode == "hard" {
				want = http.StatusUnauthorized
			}
			if w.Code != want {
				t.Fatalf("bootstrap after reset: %d, want %d: %s", w.Code, want, w.Body.String())
			}
		})
	}
}

func TestRelayLeaseRewriteHostDefaultAndOverrides(t *testing.T) {
	h := newHub(t, "")
	var rewrite atomic.Bool
	// The node protocol fake records the concrete policy passed by the real API.
	n := h.online("relay node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if preparedTopicFixture(t, w, r) {
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/relay-probe" {
			t.Errorf("unexpected relay fixture route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		var asked protocol.RelayTarget
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		rewrite.Store(asked.RewriteHost)
		if asked.TopicID == "sandbox" {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":"sandbox relay is unavailable"}`))
			return
		}
		_, _ = w.Write([]byte(`{"scheme":"http"}`))
	}))
	h.api.Relay = &relay.Leases{Config: relay.Config{Host: "relay.example", Scheme: "https"}, Store: h.store, Nodes: h.fleet}
	t.Cleanup(func() { h.api.Relay.Close() })
	for _, topic := range []store.Topic{{ID: "topic", NodeID: n.record.ID}, {ID: "sandbox", NodeID: n.record.ID}} {
		if _, err := createTestTopic(t.Context(), h.store, topic); err != nil {
			t.Fatal(err)
		}
	}
	var previous relay.Result
	for _, step := range []struct {
		global bool
		body   string
		want   bool
		status int
	}{
		{false, `{"port":1234}`, false, 201},
		{false, `{"port":1234,"rewriteHost":false}`, false, 200},
		{false, `{"port":1234,"rewriteHost":true}`, true, 201},
		{true, `{"port":1234}`, true, 200},
		{true, `{"port":1234,"rewriteHost":false}`, false, 201},
		{true, `{"port":1234,"rewriteHost":false}`, false, 200},
		{true, `{"port":1234}`, true, 201},
		{false, `{"port":1234,"rewriteHost":true}`, true, 200},
		{false, `{"port":1234}`, false, 201},
	} {
		h.call("PUT", "/api/settings/relay", map[string]bool{"rewriteHost": step.global}, 200, nil)
		var result relay.Result
		h.call("POST", "/api/topics/topic/relay-leases", json.RawMessage(step.body), step.status, &result)
		if rewrite.Load() != step.want {
			t.Fatalf("%s with default %v: node rewrite = %v", step.body, step.global, rewrite.Load())
		}
		if (result.LeaseID == previous.LeaseID) != (step.status == 200) {
			t.Fatalf("reuse for %s: previous=%+v result=%+v", step.body, previous, result)
		}
		previous = result
	}
	h.call("PUT", "/api/settings/relay", map[string]bool{"rewriteHost": true}, 200, nil)
	h.call("POST", "/api/topics/topic/relay-leases", json.RawMessage(`{"port":1234,"rewriteHost":null}`), 400, nil)
	var unchanged relay.Result
	h.call("POST", "/api/topics/topic/relay-leases", json.RawMessage(`{"port":1234,"rewriteHost":false}`), 200, &unchanged)
	if unchanged.LeaseID != previous.LeaseID || rewrite.Load() {
		t.Fatal("null request changed the active lease")
	}
	h.call("POST", "/api/topics/sandbox/relay-leases", json.RawMessage(`{"port":1234}`), 409, nil)
	if !rewrite.Load() {
		t.Fatal("sandbox request did not receive the global default")
	}
}

func TestRelayControlAndTrafficCannotUseGenericProxy(t *testing.T) {
	h := newHub(t, "")
	n := h.online("relay node", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { t.Errorf("generic proxy reached node: %s", r.RequestURI) }))
	for _, path := range []string{"relay", "relay/path/", "relay-probe", "%72elay-probe", "relay-probe/path", "%72elay/path/", "relay%2fpath/", "files/%2e%2e/relay/path/", "%2frelay/path/", "relay/path/%2e%2e/%2e%2e/files", "relay-probe/%2e%2e/files"} {
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			var problem map[string]string
			h.call(method, "/api/nodes/"+n.record.ID+"/"+path, nil, 404, &problem)
			if !strings.Contains(problem["error"], "orchestrated") {
				t.Fatal(problem)
			}
		}
	}
	if len(n.asked()) != 0 {
		t.Fatal("relay escaped the hub control surface")
	}
}

func TestGenericNodeProxyDoesNotFollowCredentialRedirect(t *testing.T) {
	h := newHub(t, "")
	var captured atomic.Int32
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { captured.Add(1); w.WriteHeader(http.StatusOK) }))
	defer capture.Close()
	n := h.online("redirecting node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, capture.URL+"/capture", http.StatusFound)
	}))
	h.call(http.MethodGet, "/api/nodes/"+n.record.ID+"/files", nil, http.StatusFound, nil)
	if captured.Load() != 0 {
		t.Fatal("credential-bearing node request followed a same-host, different-port redirect")
	}
}

// preparedTopicFixture answers what a node is asked about a topic's
// preparation: its sandbox file and the prepare command. Every topic is
// prepared, so a relay fixture node receives both.
func preparedTopicFixture(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if sandboxFileFixture(w, r) {
		return true
	}
	if r.Method != http.MethodPost || r.URL.Path != "/topic-lifecycle" {
		return false
	}
	var command protocol.LifecycleCommand
	if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
		t.Error(err)
		return true
	}
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID})
	return true
}
