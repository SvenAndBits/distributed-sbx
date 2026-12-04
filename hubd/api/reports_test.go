package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// What a node says to the hub, unasked.
//
// Driven through the real handler with the node id where the tunnel puts it,
// because the thing worth proving is what a report does to the database and to
// the page afterwards — not that a function can be called.

// reports serves this hub's node-facing handler as if the request had arrived
// over the tunnel that node dialled.
func (h *hub) reports(node string) *httptest.Server {
	h.t.Helper()

	connection, _ := h.fleet.Get(node)
	handler := h.api.ReportsForConnection(connection)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), node)))
	}))
	h.t.Cleanup(server.Close)

	return server
}

func TestNodeReadsSandboxDiagnostics(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	server := h.reports("nod_logging")
	if got := sandboxDiagnostics(t, server, http.StatusOK); got != (protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff}) {
		t.Fatalf("default sandbox diagnostics = %+v, want logging and instrumentation off", got)
	}

	if err := h.store.SetSandboxLogLevel(t.Context(), protocol.SandboxLogWarn); err != nil {
		t.Fatalf("set sandbox log level: %v", err)
	}
	if err := h.store.SetSandboxInstrumentation(t.Context(), true); err != nil {
		t.Fatalf("turn sandbox instrumentation on: %v", err)
	}
	want := protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogWarn, Instrumentation: true}
	if got := sandboxDiagnostics(t, server, http.StatusOK); got != want {
		t.Fatalf("sandbox diagnostics = %+v, want %+v", got, want)
	}
}

// Off the tunnel there is no node identity, so the diagnostics are refused.
func TestSandboxDiagnosticsRefusesOffTunnel(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	server := httptest.NewServer(h.api.Reports())
	t.Cleanup(server.Close)

	sandboxDiagnostics(t, server, http.StatusForbidden)
}

// sandboxDiagnostics fetches GET /sandbox-diagnostics, asserts the status and
// decodes a 200 answer.
func sandboxDiagnostics(t *testing.T, server *httptest.Server, status int) protocol.SandboxDiagnostics {
	t.Helper()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/sandbox-diagnostics", nil)
	if err != nil {
		t.Fatalf("build sandbox diagnostics request: %v", err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("get sandbox diagnostics: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != status {
		t.Fatalf("sandbox diagnostics status = %d, want %d", response.StatusCode, status)
	}
	var got protocol.SandboxDiagnostics
	if status == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
			t.Fatalf("decode sandbox diagnostics: %v", err)
		}
	}
	return got
}

var reportSequence atomic.Uint64

// cloneCredential fetches a topic's clone credential over the node's tunnel and
// returns the raw response, for the caller to read the status and the body.
func cloneCredential(t *testing.T, server *httptest.Server, topic string) *http.Response {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	get, err := http.NewRequestWithContext(
		ctx, http.MethodGet, server.URL+"/clone-credential?topic="+topic, nil,
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	answer, err := server.Client().Do(get)
	if err != nil {
		t.Fatalf("fetch a clone credential: %v", err)
	}

	return answer
}

// The hub hands a node the PAT to clone a sandboxed topic's repo — and only for a
// topic that node runs, and never over any operator-facing route.
func TestCloneCredentialDeliversTheToken(t *testing.T) {
	t.Parallel()

	const token = "github_pat_11ABCDE_thecloneland"
	h := newHub(t, "")

	node := h.online("a node", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_widgets", NodeID: node, Name: "widgets", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}
	if _, err := h.store.SetProjectCredential(t.Context(), token, store.ProjectCredentialMeta{
		ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Login: "an-operator", Last4: "land", Read: true, Valid: true,
	}); err != nil {
		t.Fatalf("store the credential: %v", err)
	}

	server := h.reports(node)

	answer := cloneCredential(t, server, "top_widgets")
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", answer.StatusCode)
	}
	var got struct{ Repo, Token string }
	if err := json.NewDecoder(answer.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Repo != "acme/widgets" || got.Token != token {
		t.Fatalf("got %+v, want the stored token for acme/widgets", got)
	}

	// The token is the node's alone: no operator-facing route emits it. The
	// status route answers about the same repo with meta only.
	status := h.raw(http.MethodGet, h.projectPath("/api/project-credentials/", "acme/widgets"), nil)
	defer func() { _ = status.Body.Close() }()
	body, _ := io.ReadAll(status.Body)
	if strings.Contains(string(body), token) {
		t.Fatalf("the operator route leaked the token: %s", body)
	}
}

// A node is told only about the topics it runs: another node's topic is answered
// as if it did not exist, so a node cannot fish for a repo's PAT through a topic
// it does not hold.
func TestCloneCredentialRefusesAnotherNodesTopic(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	owner := h.online("the owner", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_owned", NodeID: owner, Name: "owned", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}
	if _, err := h.store.SetProjectCredential(t.Context(), "github_pat_secret", store.ProjectCredentialMeta{
		ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Valid: true,
	}); err != nil {
		t.Fatalf("store the credential: %v", err)
	}

	// A different node asks after the owner's topic.
	answer := cloneCredential(t, h.reports("some-other-node"), "top_owned")
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404 for another node's topic", answer.StatusCode)
	}
	body, _ := io.ReadAll(answer.Body)
	if strings.Contains(string(body), "github_pat_secret") {
		t.Fatalf("a refusal carried the token: %s", body)
	}
}

// A sandboxed topic whose repo has no valid PAT is answered with an empty token
// and the repo's name: the node turns that into a named, fail-fast preparation
// error rather than an anonymous clone.
func TestCloneCredentialAnswersEmptyWhenNoPAT(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	node := h.online("a node", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_bare", NodeID: node, Name: "bare", ProjectID: h.projectID(t, "acme/unconfigured"), Repo: "acme/unconfigured", Dir: "/b",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}

	answer := cloneCredential(t, h.reports(node), "top_bare")
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", answer.StatusCode)
	}
	var got struct{ Repo, Token string }
	if err := json.NewDecoder(answer.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Repo != "acme/unconfigured" || got.Token != "" {
		t.Fatalf("got %+v, want the repo named and an empty token", got)
	}
}

// registryCredential fetches a topic's DHI registry credential over the node's
// tunnel and returns the raw response.
func registryCredential(t *testing.T, server *httptest.Server, topic string) *http.Response {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	get, err := http.NewRequestWithContext(
		ctx, http.MethodGet, server.URL+"/registry-credential?topic="+topic+"&host=dhi.io", nil,
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	answer, err := server.Client().Do(get)
	if err != nil {
		t.Fatalf("fetch a registry credential: %v", err)
	}

	return answer
}

// The hub hands a node the Docker username and PAT to pull a sandboxed topic's
// default image — and only for a topic that node runs, over the node's own
// tunnel and no other surface.
func TestRegistryCredentialDeliversThePair(t *testing.T) {
	t.Parallel()

	const token = "dckr_pat_thepulltoken"
	h := newHub(t, "")

	node := h.online("a node", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_default_image", NodeID: node, Name: "widgets", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}
	if _, err := h.store.SetRegistryCredential(t.Context(), "dhi.io", "docker-user", token); err != nil {
		t.Fatalf("store the credential: %v", err)
	}

	answer := registryCredential(t, h.reports(node), "top_default_image")
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", answer.StatusCode)
	}
	var got struct{ Username, Token string }
	if err := json.NewDecoder(answer.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Username != "docker-user" || got.Token != token {
		t.Fatalf("got username=%q token-matches=%v, want the stored pair", got.Username, got.Token == token)
	}
}

// A node is told only about the topics it runs: another node's topic is answered
// as if it did not exist, revealing nothing — not even whether a credential is
// stored at all.
func TestRegistryCredentialRefusesAnotherNodesTopic(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	owner := h.online("the owner", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_owned", NodeID: owner, Name: "owned", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}
	if _, err := h.store.SetRegistryCredential(t.Context(), "dhi.io", "docker-user", "dckr_pat_secret"); err != nil {
		t.Fatalf("store the credential: %v", err)
	}

	answer := registryCredential(t, h.reports("some-other-node"), "top_owned")
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404 for another node's topic", answer.StatusCode)
	}
	body, _ := io.ReadAll(answer.Body)
	if strings.Contains(string(body), "dckr_pat_secret") || strings.Contains(string(body), "docker-user") {
		t.Fatalf("a refusal carried the credential: %s", body)
	}
}

// Off the tunnel there is no node identity, so the handler refuses outright —
// the same answer every handler on this surface gives.
func TestRegistryCredentialRefusesOffTunnel(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	server := httptest.NewServer(h.api.Reports())
	t.Cleanup(server.Close)

	answer := registryCredential(t, server, "top_any")
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403 off the tunnel", answer.StatusCode)
	}
}

// A hub with no stored credential answers the owning node with an empty token:
// the node turns that into a named, fail-fast preparation error rather than an
// unauthenticated pull.
func TestRegistryCredentialAnswersEmptyWhenNoneStored(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")

	node := h.online("a node", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_bare", NodeID: node, Name: "bare", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/b",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}

	answer := registryCredential(t, h.reports(node), "top_bare")
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", answer.StatusCode)
	}
	var got struct{ Username, Token string }
	if err := json.NewDecoder(answer.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Token != "" {
		t.Fatal("a hub with no credential answered with a token")
	}
}

// postProvenance posts one built-provenance report over a node's tunnel and
// returns the status.
func postProvenance(t *testing.T, server *httptest.Server, provenance protocol.TopicProvenance) int {
	t.Helper()

	body, err := json.Marshal(provenance)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	post, err := http.NewRequestWithContext(
		ctx, http.MethodPost, server.URL+"/topic-provenance", bytes.NewReader(body),
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	post.Header.Set("Content-Type", "application/json")

	answer, err := server.Client().Do(post)
	if err != nil {
		t.Fatalf("post provenance: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()

	return answer.StatusCode
}

// A build's provenance lands on its topic row and the next build's replaces
// it: the badge compares against the last successful build, not a history.
func TestProvenanceReportIsStoredOnItsTopic(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_built", NodeID: node, Name: "built", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}

	server := h.reports(node)
	if status := postProvenance(t, server, protocol.TopicProvenance{
		TopicID: "top_built", RuntimeConfigHash: "v1:one", HostCommit: "commit_one",
	}); status != http.StatusNoContent {
		t.Fatalf("status %d, want 204", status)
	}

	hash, commit, recorded, err := h.store.TopicProvenance(t.Context(), "top_built")
	if err != nil || !recorded {
		t.Fatalf("read it back: %v (recorded %v)", err, recorded)
	}
	if hash != "v1:one" || commit != "commit_one" {
		t.Fatalf("stored (%q, %q), want the report", hash, commit)
	}
	if runtime, err := h.store.RuntimeConfigHash(t.Context(), "top_built"); err != nil || runtime != "v1:one" {
		t.Fatalf("runtime provenance: %q, %v", runtime, err)
	}

	// The next build replaces, never appends.
	if status := postProvenance(t, server, protocol.TopicProvenance{
		TopicID: "top_built", RuntimeConfigHash: "v1:two", HostCommit: "commit_two",
	}); status != http.StatusNoContent {
		t.Fatalf("second status %d, want 204", status)
	}
	hash, commit, _, err = h.store.TopicProvenance(t.Context(), "top_built")
	if err != nil || hash != "v1:two" || commit != "commit_two" {
		t.Fatalf("replaced (%q, %q): %v, want the second report", hash, commit, err)
	}
}

// The report is validated like a denial's: only the topic's own node may
// write it, the topic and hash are named, and a refused report stores nothing.
func TestProvenanceReportRefusesWhatItMust(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("the owner", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_owned", NodeID: node, Name: "owned", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}

	whole := protocol.TopicProvenance{TopicID: "top_owned", RuntimeConfigHash: "v1:hash", HostCommit: "commit"}
	noTopic, noHash := whole, whole
	noTopic.TopicID = ""
	noHash.RuntimeConfigHash = ""

	if status := postProvenance(t, h.reports(node), noTopic); status != http.StatusBadRequest {
		t.Errorf("a topicless report answered %d, want 400", status)
	}
	// An empty hash is the store's "not recorded" mark, and no successful
	// build produces one — refused before it can masquerade as absence.
	if status := postProvenance(t, h.reports(node), noHash); status != http.StatusBadRequest {
		t.Errorf("a hashless report answered %d, want 400", status)
	}
	if status := postProvenance(t, h.reports("some-other-node"), whole); status != http.StatusNotFound {
		t.Errorf("another node's report answered %d, want 404", status)
	}

	if _, _, recorded, err := h.store.TopicProvenance(t.Context(), "top_owned"); err != nil || recorded {
		t.Fatalf("a refused report reached the store: %v (recorded %v)", err, recorded)
	}
}

func postNetworkApplied(t *testing.T, server *httptest.Server, applied protocol.TopicNetworkApplied) int {
	t.Helper()

	body, err := json.Marshal(applied)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	return postNetworkAppliedBody(t, server, body)
}

func postNetworkAppliedBody(t *testing.T, server *httptest.Server, body []byte) int {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	post, err := http.NewRequestWithContext(
		ctx, http.MethodPost, server.URL+"/topic-network-applied", bytes.NewReader(body),
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	post.Header.Set("Content-Type", "application/json")

	answer, err := server.Client().Do(post)
	if err != nil {
		t.Fatalf("post applied network policy: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()

	return answer.StatusCode
}

func TestAppliedNetworkReportIsTunnelAuthenticatedAndReplacesItsSnapshot(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	owner := h.online("the owner", &machine{}).record.ID
	h.sandboxedTopicOn(owner, "top_vm", "sandboxed work")
	initial, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  allow: [api.example.com]\n"})
	if err != nil {
		t.Fatal(err)
	}

	offTunnel := httptest.NewServer(h.api.Reports())
	t.Cleanup(offTunnel.Close)
	first := protocol.TopicNetworkApplied{
		EnvironmentGeneration: 1, FleetAllow: []string{},
		TopicID: "top_vm", Generation: initial.Generation,
		AppliedAt: time.Date(2026, time.August, 22, 8, 30, 0, 123000000, time.UTC),
		Allow:     []string{"API.Example.COM:443", "registry.example.com:8443"},
	}
	if status := postNetworkApplied(t, offTunnel, first); status != http.StatusForbidden {
		t.Fatalf("off-tunnel status = %d, want 403", status)
	}
	if status := postNetworkApplied(t, h.reports("some-other-node"), first); status != http.StatusNotFound {
		t.Fatalf("another node's status = %d, want 404", status)
	}
	if _, found, err := h.store.TopicNetworkApplied(t.Context(), "top_vm"); err != nil || found {
		t.Fatalf("a refused report reached the store: found %v, err %v", found, err)
	}

	server := h.reports(owner)
	if status := postNetworkApplied(t, server, first); status != http.StatusNoContent {
		t.Fatalf("first status = %d, want 204", status)
	}
	stored, found, err := h.store.TopicNetworkApplied(t.Context(), "top_vm")
	if err != nil || !found {
		t.Fatalf("read first snapshot: found %v, err %v", found, err)
	}
	if stored.Generation != first.Generation || !stored.AppliedAt.Equal(first.AppliedAt) ||
		!slices.Equal(stored.Allow, first.Allow) {
		t.Fatalf("stored = %+v, want the report exactly", stored)
	}

	changed, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  allow: [other.example.com]\n", Generation: initial.Generation})
	if err != nil {
		t.Fatal(err)
	}
	second := protocol.TopicNetworkApplied{TopicID: "top_vm", EnvironmentGeneration: 1, FleetAllow: []string{}, Generation: changed.Generation, AppliedAt: first.AppliedAt.Add(time.Minute), Allow: []string{}}
	if status := postNetworkApplied(t, server, second); status != http.StatusNoContent {
		t.Fatalf("replacement status = %d, want 204", status)
	}
	stored, found, err = h.store.TopicNetworkApplied(t.Context(), "top_vm")
	if err != nil || !found {
		t.Fatalf("read replacement: found %v, err %v", found, err)
	}
	if stored.Generation != second.Generation || !stored.AppliedAt.Equal(second.AppliedAt) ||
		stored.Allow == nil || len(stored.Allow) != 0 {
		t.Fatalf("replacement = %+v, want the second snapshot including its empty rule set", stored)
	}
}

func TestAppliedNetworkReportValidatesItsPayload(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	owner := h.online("the owner", &machine{}).record.ID
	h.sandboxedTopicOn(owner, "top_vm", "sandboxed work")
	server := h.reports(owner)
	at := time.Date(2026, time.August, 22, 8, 30, 0, 0, time.UTC)

	for name, body := range map[string][]byte{
		"malformed JSON": []byte(`{"topicId":`),
		"missing topic":  mustJSON(t, protocol.TopicNetworkApplied{AppliedAt: at, Allow: []string{}}),
		"missing time":   mustJSON(t, protocol.TopicNetworkApplied{TopicID: "top_vm", Allow: []string{}}),
		"missing rules":  mustJSON(t, protocol.TopicNetworkApplied{TopicID: "top_vm", AppliedAt: at}),
	} {
		t.Run(name, func(t *testing.T) {
			if status := postNetworkAppliedBody(t, server, body); status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", status)
			}
		})
	}
	if _, found, err := h.store.TopicNetworkApplied(t.Context(), "top_vm"); err != nil || found {
		t.Fatalf("an invalid report reached the store: found %v, err %v", found, err)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()

	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return body
}

// postDenials posts one topic-denial report over a node's tunnel and returns
// the status.
func postDenials(t *testing.T, server *httptest.Server, denials protocol.TopicDenials) int {
	t.Helper()

	body, err := json.Marshal(denials)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	post, err := http.NewRequestWithContext(
		ctx, http.MethodPost, server.URL+"/topic-denials", bytes.NewReader(body),
	)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	post.Header.Set("Content-Type", "application/json")

	answer, err := server.Client().Do(post)
	if err != nil {
		t.Fatalf("post denials: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()

	return answer.StatusCode
}

// A denial report lands in the hub's durable aggregate — the whole point of
// the route — and the next report from the same run replaces its totals.
func TestDenialReportIsStoredOnItsTopic(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a node", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_vm", NodeID: node, Name: "sandboxed", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}

	seen := time.Date(2026, time.August, 18, 9, 0, 0, 0, time.UTC)
	server := h.reports(node)
	if status := postDenials(t, server, protocol.TopicDenials{
		TopicID:    "top_vm",
		Hosts:      []protocol.DeniedHost{{Peer: "example.com", Port: "443", Count: 3, LastSeen: seen}},
		Saturation: &protocol.DenialSaturation{Count: 4, LastSeen: seen},
	}); status != http.StatusNoContent {
		t.Fatalf("status %d, want 204", status)
	}
	if status := postDenials(t, server, protocol.TopicDenials{
		TopicID: "top_vm",
		Hosts: []protocol.DeniedHost{
			{Peer: "example.com", Port: "443", Count: 5, LastSeen: seen.Add(time.Minute)},
		},
	}); status != http.StatusNoContent {
		t.Fatalf("second status %d, want 204", status)
	}

	stored, err := h.store.TopicDenials(t.Context(), "top_vm")
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored = %+v, %v; want one destination", stored, err)
	}
	if stored[0].Peer != "example.com" || stored[0].Port != "443" || stored[0].Count != 5 ||
		!stored[0].FirstSeen.Equal(seen) || !stored[0].LastSeen.Equal(seen.Add(time.Minute)) {
		t.Fatalf("stored = %+v, want the second report's running total", stored[0])
	}
	saturation, found, err := h.store.TopicDenialSaturation(t.Context(), "top_vm")
	if err != nil || !found || saturation.Count != 4 || !saturation.LastSeen.Equal(seen) {
		t.Fatalf("stored saturation = %+v, %v, found %v", saturation, err, found)
	}
}

// A denial report is refused when it must be, and a refused report stores
// nothing — another node cannot write denials onto a topic it does not run.
func TestDenialReportRefusesWhatItMust(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("the owner", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_owned", NodeID: node, Name: "owned", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record the topic: %v", err)
	}

	whole := protocol.TopicDenials{
		TopicID: "top_owned",
		Hosts:   []protocol.DeniedHost{{Peer: "example.com", Port: "443", Count: 1}},
	}
	noTopic := whole
	noTopic.TopicID = ""

	if status := postDenials(t, h.reports(node), noTopic); status != http.StatusBadRequest {
		t.Errorf("a topicless report answered %d, want 400", status)
	}
	if status := postDenials(t, h.reports("some-other-node"), whole); status != http.StatusNotFound {
		t.Errorf("another node's report answered %d, want 404", status)
	}

	if stored, err := h.store.TopicDenials(t.Context(), "top_owned"); err != nil || len(stored) != 0 {
		t.Fatalf("a refused report reached the store: %+v, %v", stored, err)
	}
}

// The claim SBX-19's startup reap deletes on: a node names the topics it found
// sandbox resources for, and the hub says which of them it still has. The node
// cannot work this out for itself — it persists no topic list — so a wrong
// answer here is a deleted VM.
func TestSurvivingTopicsAnswersForTheTopicsAskedAbout(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	mine := h.online("the asking node", &machine{}).record.ID
	theirs := h.online("another node", &machine{}).record.ID

	for _, topic := range []store.Topic{
		{ID: "top_sandboxed", NodeID: mine, Name: "sandboxed", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w"},
		// A topic with no lifecycle record survives too: filtering on the
		// record could only narrow an answer — and an answer narrowed by
		// mistake is a deletion.
		{ID: "top_unrecorded", NodeID: mine, Name: "unrecorded", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w"},
		// And an archived one, which is the narrowing that would cost the most:
		// an archived topic's disk is a snapshot and nothing else, so dropping
		// it deletes exactly the work SBX-16 restores from. The hub archives in
		// a different table than it keeps topics in, which is why this passes
		// today — and why it is asserted rather than assumed.
		{ID: "top_archived", NodeID: mine, Name: "archived", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w"},
		// Filed under another node. It still exists, so it still survives: the
		// question is whether the topic is a topic, not whose it is. A node
		// that re-enrolled owns nothing at all, and answering per node would
		// tell it to delete its whole machine.
		{ID: "top_elsewhere", NodeID: theirs, Name: "elsewhere", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w"},
	} {
		if _, err := createTestTopic(t.Context(), h.store, topic); err != nil {
			t.Fatalf("record %s: %v", topic.ID, err)
		}
	}

	archived := true
	view, err := h.store.SetTopicView(t.Context(), mine, "top_archived", store.TopicViewPatch{Archived: &archived})
	if err != nil {
		t.Fatalf("archive top_archived: %v", err)
	}
	if !view.Archived {
		t.Fatal("the topic meant to be archived is not: the answer below would prove nothing")
	}

	asked := []string{"top_sandboxed", "top_unrecorded", "top_archived", "top_elsewhere", "top_forgotten"}
	got := survivingTopics(t, h.reports(mine), asked)
	want := []string{"top_sandboxed", "top_unrecorded", "top_archived", "top_elsewhere"}
	if !slices.Equal(got, want) {
		t.Fatalf("surviving = %v, want %v — every topic that exists, and only the forgotten one dropped", got, want)
	}

	// A node whose topics the hub really has forgotten gets them all back as
	// gone, which is the positive statement the reap acts on — distinct from
	// no answer at all.
	if got := survivingTopics(t, h.reports(mine), []string{"top_gone_a", "top_gone_b"}); len(got) != 0 {
		t.Fatalf("surviving = %v, want none of them", got)
	}
	// And asking about nothing answers nothing rather than everything.
	if got := survivingTopics(t, h.reports(mine), []string{}); len(got) != 0 {
		t.Fatalf("surviving = %v for an empty question, want none", got)
	}
}

// A body that names no list is refused rather than answered with an empty one.
// The asker deletes whatever is missing from the answer, so "none of them
// survive" and "I could not read the question" are opposite instructions, and
// the second must never arrive wearing the first's clothes.
func TestSurvivingTopicsRefusesAQuestionItCannotRead(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("the asking node", &machine{}).record.ID
	if _, err := createTestTopic(t.Context(), h.store, store.Topic{
		ID: "top_alive", NodeID: node, Name: "alive", ProjectID: h.projectID(t, "acme/widgets"), Repo: "acme/widgets", Dir: "/w",
	}); err != nil {
		t.Fatalf("record top_alive: %v", err)
	}

	for _, body := range []string{"", "{}", `{"topics":null}`, "not json at all"} {
		status := survivingTopicsStatus(t, h.reports(node), body)
		if status == http.StatusOK {
			t.Fatalf("a body of %q was answered 200; a node would read that as a verdict to delete", body)
		}
	}
}

// survivingTopicsStatus posts a raw body and returns the status only.
func survivingTopicsStatus(t *testing.T, server *httptest.Server, body string) int {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	post, err := http.NewRequestWithContext(ctx, http.MethodPost,
		server.URL+"/surviving-topics", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	post.Header.Set("Content-Type", "application/json")

	answer, err := server.Client().Do(post)
	if err != nil {
		t.Fatalf("ask which topics survive: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()

	return answer.StatusCode
}

// survivingTopics asks over a node's tunnel which of the given topics remain.
func survivingTopics(t *testing.T, server *httptest.Server, topics []string) []string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	asked, err := json.Marshal(struct {
		Topics []string `json:"topics"`
	}{Topics: topics})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost,
		server.URL+"/surviving-topics", strings.NewReader(string(asked)))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	post.Header.Set("Content-Type", "application/json")

	answer, err := server.Client().Do(post)
	if err != nil {
		t.Fatalf("ask which topics survive: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()

	if answer.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", answer.StatusCode)
	}
	var body struct {
		Surviving []string `json:"surviving"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return body.Surviving
}

// postLifecycleReport posts one over the pretend tunnel and returns the status.
func postLifecycleReport(t *testing.T, server *httptest.Server, report protocol.LifecycleProgressReport) int {
	t.Helper()

	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		server.URL+"/topic-lifecycle-reports", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("build report request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("post report: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	return response.StatusCode
}

func postLifecycleIdleStop(t *testing.T, server *httptest.Server, report protocol.LifecycleIdleStopReport) int {
	t.Helper()

	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal idle-stop report: %v", err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		server.URL+"/topic-lifecycle-idle-stops", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("build idle-stop report request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("post idle-stop report: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	return response.StatusCode
}

// A node's progress reports move the durable lifecycle: running with a phase,
// then success, each advancing the revision — and every settled verdict is
// acknowledged so the node stops carrying it, a conflicting reuse included.
func TestLifecycleReportsMoveTheTopicAndAreAcknowledged(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	catcher := &commandCatcher{}
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "sandboxed work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID
	operationID := accepted.Lifecycle.Operation.ID
	daemon := "ins_" + node.record.ID
	server := h.reports(node.record.ID)

	h.awaitLifecycleCommand(topicID, operationID, catcher.caught)
	running := protocol.LifecycleProgressReport{
		TopicID: topicID, OperationID: operationID, Generation: 1, Daemon: daemon, Seq: 1,
		Status: protocol.OperationRunning, Phase: "cloning",
	}
	if status := postLifecycleReport(t, server, running); status != http.StatusNoContent {
		t.Fatalf("running status = %d, want 204", status)
	}
	var snap protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &snap)
	if snap.State != protocol.LifecyclePreparing || snap.Operation.Status != protocol.OperationRunning ||
		snap.Operation.Phase != "cloning" || snap.Revision != 2 {
		t.Fatalf("after running: %+v op %+v", snap, snap.Operation)
	}

	// The applied sequence again is idempotent; reused with a different
	// payload it is a node bug, acknowledged and dropped, changing nothing.
	if status := postLifecycleReport(t, server, running); status != http.StatusNoContent {
		t.Fatalf("duplicate status = %d, want 204", status)
	}
	conflicting := running
	conflicting.Phase = "someone else's phase"
	if status := postLifecycleReport(t, server, conflicting); status != http.StatusNoContent {
		t.Fatalf("conflicting status = %d, want 204", status)
	}
	// Dropped, not applied: the record still says what the genuine report
	// said, and the revision did not move.
	var afterConflict protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &afterConflict)
	if afterConflict.Revision != 2 || afterConflict.Operation.Phase != "cloning" {
		t.Fatalf("the conflicting reuse was applied: %+v", afterConflict.Operation)
	}

	done := protocol.LifecycleProgressReport{
		TopicID: topicID, OperationID: operationID, Generation: 1, Daemon: daemon, Seq: 2,
		Status: protocol.OperationSucceeded,
	}
	if status := postLifecycleReport(t, server, done); status != http.StatusNoContent {
		t.Fatalf("success status = %d, want 204", status)
	}
	// A fresh value on purpose: decoding into the earlier snapshot would keep
	// nested fields the success answer omits, and this assertion is exactly
	// about one of them.
	var settled protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &settled)
	if settled.State != protocol.LifecycleReady || settled.Operation.Status != protocol.OperationSucceeded {
		t.Fatalf("after success: %+v op %+v", settled, settled.Operation)
	}
	if settled.Operation.Phase != "" {
		t.Fatalf("a stale phase leaked into the record: %+v", settled.Operation)
	}
}

func TestLifecycleIdleStopMovesReadyToStoppedAndAcknowledgesHistory(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	catcher := &commandCatcher{}
	node := h.online("a node", catcher)
	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "sandboxed work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID
	operationID := accepted.Lifecycle.Operation.ID
	daemon := "ins_" + node.record.ID
	server := h.reports(node.record.ID)
	h.awaitLifecycleCommand(topicID, operationID, catcher.caught)
	for _, report := range []protocol.LifecycleProgressReport{
		{TopicID: topicID, OperationID: operationID, Generation: 1, Daemon: daemon, Seq: 1, Status: protocol.OperationRunning},
		{TopicID: topicID, OperationID: operationID, Generation: 1, Daemon: daemon, Seq: 2, Status: protocol.OperationSucceeded},
	} {
		if status := postLifecycleReport(t, server, report); status != http.StatusNoContent {
			t.Fatalf("progress status = %d, want 204", status)
		}
	}
	var prepared protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &prepared)
	if prepared.State != protocol.LifecycleReady || prepared.Revision != 3 {
		t.Fatalf("idle-stop fixture is not ready: %+v failure=%+v operation=%+v", prepared, prepared.Failure, prepared.Operation)
	}

	// A prior daemon and a wrong generation are stale history: acknowledged,
	// but neither can move the ready topic.
	for _, stale := range []protocol.LifecycleIdleStopReport{
		{TopicID: topicID, Daemon: "ins_old", Seq: 1, Generation: 1, ObservedOperationID: operationID},
		{TopicID: topicID, Daemon: daemon, Seq: 1, Generation: 2, ObservedOperationID: operationID},
		{TopicID: topicID, Daemon: daemon, Seq: 1, Generation: 1, ObservedOperationID: "opn_old"},
	} {
		if status := postLifecycleIdleStop(t, server, stale); status != http.StatusNoContent {
			t.Fatalf("stale status = %d, want 204", status)
		}
	}
	var ready protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &ready)
	if ready.State != protocol.LifecycleReady || ready.Revision != 3 {
		t.Fatalf("stale idle stop changed ready lifecycle: %+v", ready)
	}

	report := protocol.LifecycleIdleStopReport{
		TopicID: topicID, Daemon: daemon, Seq: 2, Generation: 1, ObservedOperationID: operationID,
	}
	if status := postLifecycleIdleStop(t, server, report); status != http.StatusNoContent {
		t.Fatalf("idle-stop status = %d, want 204", status)
	}
	var stopped protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &stopped)
	if stopped.State != protocol.LifecycleStopped || stopped.Revision != 4 {
		t.Fatalf("after idle stop: %+v", stopped)
	}

	if status := postLifecycleIdleStop(t, server, report); status != http.StatusNoContent {
		t.Fatalf("duplicate status = %d, want 204", status)
	}
	var duplicate protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &duplicate)
	if duplicate.Revision != stopped.Revision {
		t.Fatalf("duplicate advanced revision from %d to %d", stopped.Revision, duplicate.Revision)
	}
}

// A report is applied only against the reporting node's own topic, and a
// report about a topic with no lifecycle record invents nothing.
func TestLifecycleReportsRespectOwnershipAndAbsence(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	catcher := &commandCatcher{}
	node := h.online("a node", catcher)
	other := h.online("another node", nothing())

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)

	// The other node reporting on this topic is refused by ownership.
	h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, catcher.caught)
	imposter := h.reports(other.record.ID)
	status := postLifecycleReport(t, imposter, protocol.LifecycleProgressReport{
		TopicID: accepted.Topic.ID, OperationID: accepted.Lifecycle.Operation.ID,
		Generation: 1, Daemon: "ins_" + other.record.ID, Seq: 1, Status: protocol.OperationRunning,
	})
	if status != http.StatusNotFound {
		t.Fatalf("imposter status = %d, want 404", status)
	}
}

// SBX-04.9: the wire between the node's warning and the client that draws it.
//
// The node reports what it went ahead despite; the hub persists it and serves
// it on the lifecycle route every client reads. Both halves are one line each
// in this package, and without this test either could be deleted with every
// other test on the row still passing while the warning reached nobody.
func TestALifecycleReportsWarningsReachTheClientAndClear(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	catcher := &commandCatcher{}
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "sandboxed work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID
	operationID := accepted.Lifecycle.Operation.ID
	daemon := "ins_" + node.record.ID
	server := h.reports(node.record.ID)

	h.awaitLifecycleCommand(topicID, operationID, catcher.caught)
	undeclared := "PERSONAL_KEY is in this project's secret sources but not in secrets.allow, so it was not injected"
	warned := protocol.LifecycleProgressReport{
		TopicID: topicID, OperationID: operationID, Generation: 1, Daemon: daemon, Seq: 1,
		Status: protocol.OperationRunning, Phase: "cloning", Warnings: []string{undeclared},
	}
	if status := postLifecycleReport(t, server, warned); status != http.StatusNoContent {
		t.Fatalf("warned status = %d, want 204", status)
	}

	var snap protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &snap)
	if !slices.Equal(snap.Operation.Warnings, []string{undeclared}) {
		t.Fatalf("warnings on the wire = %v, want the one the node reported", snap.Operation.Warnings)
	}
	// A warning is not a failure: the operation is running and unfailed.
	if snap.Operation.Status != protocol.OperationRunning || snap.Operation.Failure != nil {
		t.Errorf("a warning changed the operation: %+v", snap.Operation)
	}

	// The operator fixes the project, so the next report carries none — and
	// the route stops claiming it rather than keeping the last one it saw.
	cleared := protocol.LifecycleProgressReport{
		TopicID: topicID, OperationID: operationID, Generation: 1, Daemon: daemon, Seq: 2,
		Status: protocol.OperationSucceeded,
	}
	if status := postLifecycleReport(t, server, cleared); status != http.StatusNoContent {
		t.Fatalf("cleared status = %d, want 204", status)
	}
	var settled protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &settled)
	if len(settled.Operation.Warnings) != 0 {
		t.Errorf("warnings = %v, want none once the node stopped reporting one", settled.Operation.Warnings)
	}
}

// The node's session report routes are gone from the hub. A node that still
// posts to them gets 404 and nothing else changes: the topic's lifecycle
// reports on the same tunnel are applied as before.
func TestRemovedSessionReportRoutesAnswerNotFoundAndLeaveLifecycleAlone(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/payments-api", 71)
	catcher := &commandCatcher{}
	node := h.online("a node", catcher)

	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "name": "sandboxed work", "projectId": h.projectID(t, "acme/payments-api"),
		"dir": "/srv/projects/payments-api",
	}, http.StatusAccepted, &accepted)
	topicID := accepted.Topic.ID
	operationID := accepted.Lifecycle.Operation.ID
	server := h.reports(node.record.ID)
	h.awaitLifecycleCommand(topicID, operationID, catcher.caught)

	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/reports"},
		{http.MethodPost, "/reports/transition"},
		{http.MethodPost, "/session-creation-intents"},
		{http.MethodPost, "/session-labels"},
		{http.MethodGet, "/session-families/ses_1"},
		{http.MethodGet, "/session-phases/ses_1"},
	} {
		request, err := http.NewRequestWithContext(t.Context(), route.method, server.URL+route.path,
			bytes.NewReader([]byte(`{"sessionId":"ses_1","topicId":"`+topicID+`"}`)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", route.method, route.path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s answered %d, want 404", route.method, route.path, response.StatusCode)
		}
	}

	if status := postLifecycleReport(t, server, protocol.LifecycleProgressReport{
		TopicID: topicID, OperationID: operationID, Generation: 1, Daemon: "ins_" + node.record.ID, Seq: 1,
		Status: protocol.OperationSucceeded,
	}); status != http.StatusNoContent {
		t.Fatalf("lifecycle report after the removed routes = %d, want 204", status)
	}
	var settled protocol.TopicLifecycle
	h.call(http.MethodGet, "/api/topics/"+topicID+"/lifecycle", nil, http.StatusOK, &settled)
	if settled.State != protocol.LifecycleReady || settled.Operation.Status != protocol.OperationSucceeded {
		t.Fatalf("lifecycle after the removed routes = %+v op %+v", settled, settled.Operation)
	}
}
