package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAProxiedRequestArrivesWithTheNodesOwnCredential(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entries":[]}`))
	}))

	var answered map[string]any
	h.call(http.MethodGet, "/api/nodes/"+n.record.ID+"/files", nil, http.StatusOK, &answered)

	forwarded := n.firstRequest(t)
	if got := forwarded.Header.Get("Authorization"); got != "Bearer "+n.token {
		t.Fatalf("the node saw %q", got)
	}
	if forwarded.URL.Path != "/files" {
		t.Fatalf("the node saw path %q", forwarded.URL.Path)
	}
}

// The operator's own token is the header that must never cross this hop. A node
// runs an agent that writes and executes code; one handed the hub's session
// token could drive the hub, and so every other node, as the operator.
func TestTheOperatorsTokenDoesNotReachTheNode(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", nothing())

	h.call(http.MethodGet, "/api/nodes/"+n.record.ID+"/files", nil, http.StatusOK, nil)

	forwarded := n.firstRequest(t)
	if got := forwarded.Header.Get("Authorization"); got == "Bearer "+h.token {
		t.Fatal("the node was handed the operator's session token")
	}
	if forwarded.Header.Get("Cookie") != "" {
		t.Fatalf("a cookie crossed the proxy: %q", forwarded.Header.Get("Cookie"))
	}
}

func TestAQueryStringSurvivesTheProxy(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", nothing())

	h.call(http.MethodGet, "/api/nodes/"+n.record.ID+"/files?root=%2Fwork&path=src",
		nil, http.StatusOK, nil)

	forwarded := n.firstRequest(t)
	if forwarded.URL.RawQuery != "root=%2Fwork&path=src" {
		t.Fatalf("the node saw query %q", forwarded.URL.RawQuery)
	}
}

// The two mutating file routes are POSTs with everything in the query, and
// the proxy is generic: method, path and query all reach the node untouched,
// which is what makes them work across the hop.
func TestTheMoveAndMkdirRoutesReachTheNodeIntact(t *testing.T) {
	t.Parallel()

	for _, target := range []string{
		"/files/move?root=%2Fwork&path=%2Fwork%2Fa.txt&to=%2Fwork%2Fdocs%2Fa.txt&overwrite=true&topic=tpc_1",
		"/files/create?root=%2Fwork&path=%2Fwork%2Fdocs&dir=true&topic=tpc_1",
	} {
		h := newHub(t, "")
		n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))

		h.call(http.MethodPost, "/api/nodes/"+n.record.ID+target, nil, http.StatusNoContent, nil)

		forwarded := n.firstRequest(t)
		path, query, _ := strings.Cut(target, "?")
		if forwarded.Method != http.MethodPost {
			t.Errorf("%s: the node saw method %q", path, forwarded.Method)
		}
		if forwarded.URL.Path != path {
			t.Errorf("the node saw path %q, want %q", forwarded.URL.Path, path)
		}
		if forwarded.URL.RawQuery != query {
			t.Errorf("%s: the node saw query %q, want %q", path, forwarded.URL.RawQuery, query)
		}
	}
}

// File metadata crosses the proxy, but a node cannot set hub cookies or policy.
func TestFileMetadataCrossesTheProxyWithoutPrivateHeaders(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"1757160000123456789-11"`)
		w.Header().Set("Last-Modified", "Wed, 06 Sep 2026 10:00:00 GMT")
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Set-Cookie", "node-secret=private")
		w.Header().Set("Access-Control-Allow-Origin", "https://evil.example")
		w.Header().Set("X-Node-Private", "private")
		w.WriteHeader(http.StatusOK)
	}))

	response := h.raw(http.MethodGet,
		"/api/nodes/"+n.record.ID+"/files/content?root=%2Fwork&path=%2Fwork%2Fa.txt", nil)
	defer func() { _ = response.Body.Close() }()

	if got := response.Header.Get("ETag"); got != `"1757160000123456789-11"` {
		t.Errorf("ETag = %q, want the node's own", got)
	}
	if got := response.Header.Get("Last-Modified"); got != "Wed, 06 Sep 2026 10:00:00 GMT" {
		t.Errorf("Last-Modified = %q, want the node's own", got)
	}
	for _, name := range []string{"Set-Cookie", "X-Node-Private"} {
		if got := response.Header.Get(name); got != "" {
			t.Errorf("private header %s crossed the proxy: %q", name, got)
		}
	}
	if got := response.Header.Get("Access-Control-Allow-Origin"); got != appOrigin {
		t.Errorf("node replaced hub CORS policy: %q", got)
	}
}

// The Changes face reads the committed bytes through this hop like any other
// file read: path and query reach the node untouched, and the body comes back
// with the type the node sniffed for it.
func TestTheHeadRouteCrossesTheProxy(t *testing.T) {
	t.Parallel()

	const target = "/files/head?root=%2Fwork&path=%2Fwork%2Fnotes.txt&topic=tpc_1"
	h := newHub(t, "")
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("as committed\n"))
	}))

	response := h.raw(http.MethodGet, "/api/nodes/"+n.record.ID+target, nil)
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET the head route = %d, want 200", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the body: %v", err)
	}
	if string(body) != "as committed\n" {
		t.Errorf("the browser saw %q, want the node's committed bytes", body)
	}
	if got := response.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("the browser saw type %q, want the node's own", got)
	}

	forwarded := n.firstRequest(t)
	path, query, _ := strings.Cut(target, "?")
	if forwarded.URL.Path != path {
		t.Errorf("the node saw path %q, want %q", forwarded.URL.Path, path)
	}
	if forwarded.URL.RawQuery != query {
		t.Errorf("the node saw query %q, want %q", forwarded.URL.RawQuery, query)
	}
}

func TestABodyAndAStatusBothCrossTheProxy(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		var asked struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(body, &asked)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"ses_1","name":"` + asked.Name + `"}`))
	}))

	var created struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	// A POST that rides the generic proxy: this test is about the proxy
	// carrying bytes it never looks at.
	h.call(http.MethodPost, "/api/nodes/"+n.record.ID+"/test-command",
		map[string]string{"name": "a command"}, http.StatusCreated, &created)

	if created.ID != "ses_1" || created.Name != "a command" {
		t.Fatalf("the answer came back as %+v", created)
	}

	forwarded := n.firstRequest(t)
	if forwarded.Method != http.MethodPost {
		t.Fatalf("the node saw method %q", forwarded.Method)
	}
	if forwarded.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("the node saw content type %q", forwarded.Header.Get("Content-Type"))
	}
}

func TestTheNodesRefusalIsPassedOnUnchanged(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"that file is locked"}`))
	}))

	var problem struct {
		Error string `json:"error"`
	}
	h.call(http.MethodGet, "/api/nodes/"+n.record.ID+"/files/content",
		nil, http.StatusConflict, &problem)

	if problem.Error != "that file is locked" {
		t.Fatalf("the hub rewrote the node's answer: %q", problem.Error)
	}
}

// Unreachable and unknown are the same answer on purpose: to a browser asking
// for a node it cannot have, they are the same situation.
func TestANodeThatIsNotConnectedIsABadGateway(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	record := h.enroll("an absent node")

	for _, id := range []string{record.ID, "nod_never_existed"} {
		h.call(http.MethodGet, "/api/nodes/"+id+"/files", nil, http.StatusBadGateway, nil)
	}
}

func TestOnlyFileContentIsForcedToDownload(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Disposition", "inline")
		w.Header().Set("Content-Security-Policy", "default-src *")
		_, _ = io.WriteString(w, "<script>unsafe()</script>")
	}))

	for _, route := range []string{"files/content", "files/head", "files", "git/diff"} {
		response := h.raw(http.MethodGet, "/api/nodes/"+n.record.ID+"/"+route, nil)
		_ = response.Body.Close()
		fileContent := route == "files/content" || route == "files/head"
		for name, value := range map[string]string{
			"Content-Disposition":     "attachment",
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "sandbox; default-src 'none'",
		} {
			want := ""
			if fileContent {
				want = value
			}
			if got := response.Header.Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", route, name, got, want)
			}
		}
	}
}

func TestRangesAndValidatorsCrossTheProxy(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	const etag = `"file-version"`
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 2-5/10")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "2345")
	}))
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.url+"/api/nodes/"+n.record.ID+"/files/content", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+h.token)
	request.Header.Set("Cookie", "operator=private")
	request.Header.Set("X-Operator-Private", "private")
	request.Header.Set("Range", "bytes=2-5")
	request.Header.Set("If-Range", etag)
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusPartialContent {
		t.Fatalf("status = %d", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil || string(body) != "2345" {
		t.Fatalf("body = %q, error = %v", body, err)
	}
	for name, want := range map[string]string{"Content-Range": "bytes 2-5/10", "Accept-Ranges": "bytes", "ETag": etag} {
		if got := response.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	forwarded := n.firstRequest(t)
	for name, want := range map[string]string{
		"Range": "bytes=2-5", "If-Range": etag, "Authorization": "Bearer " + n.token,
		"Cookie": "", "X-Operator-Private": "",
	} {
		if got := forwarded.Header.Get(name); got != want {
			t.Errorf("forwarded %s = %q, want %q", name, got, want)
		}
	}
}

func TestProxyHeaderDeadlineDoesNotTruncateTheBody(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	const deadline = 250 * time.Millisecond
	h.api.NodeResponseHeaderTimeout = deadline
	release := make(chan struct{})
	releaseBody := sync.OnceFunc(func() { close(release) })
	defer releaseBody()
	canceled := make(chan struct{})
	prefix := strings.Repeat("a", 8192)
	n := h.online("a node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, prefix)
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, "complete")
		case <-r.Context().Done():
			close(canceled)
		}
	}))
	response := h.raw(http.MethodGet, "/api/nodes/"+n.record.ID+"/files/content", nil)
	defer func() { _ = response.Body.Close() }()
	// Reading one byte proves the headers arrived, without waiting for bytes
	// the downstream HTTP writer may retain in its buffer until the next write.
	first := make([]byte, 1)
	if _, err := io.ReadFull(response.Body, first); err != nil || string(first) != prefix[:1] {
		t.Fatalf("first body bytes = %q, error = %v", first, err)
	}
	// Deliberately hold the upstream body beyond the configured header deadline.
	// The channel, not a sleep, controls when the node may finish the response.
	timer := time.NewTimer(2 * deadline)
	defer timer.Stop()
	select {
	case <-canceled:
		t.Fatal("header deadline canceled the body")
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	releaseBody()
	rest, err := io.ReadAll(response.Body)
	if err != nil || string(rest) != prefix[1:]+"complete" {
		t.Fatalf("remaining body = %q, error = %v", rest, err)
	}
}

func TestProxyHeaderDeadlineRejectsANodeWithoutHeaders(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	h.api.NodeResponseHeaderTimeout = 50 * time.Millisecond
	n := h.online("a node", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	h.call(http.MethodGet, "/api/nodes/"+n.record.ID+"/files/content", nil, http.StatusBadGateway, nil)
}
