package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func (a *API) githubRequestTotal() uint64 {
	var total uint64
	for i := range a.githubRequests {
		total += a.githubRequests[i].Load()
	}
	return total
}

type githubLogBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *githubLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *githubLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func githubObservationLogger() (*slog.Logger, *githubLogBuffer) {
	b := &githubLogBuffer{}
	return slog.New(slog.NewJSONHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})), b
}

type githubExchangeLog struct {
	Message          string          `json:"msg"`
	Operation        string          `json:"operation"`
	Principal        string          `json:"principal"`
	Instance         string          `json:"instance"`
	ConnectionID     int64           `json:"connection_id"`
	Revision         int64           `json:"revision"`
	ProjectID        int64           `json:"project_id"`
	Status           int             `json:"status"`
	Failed           bool            `json:"failed"`
	Resource         string          `json:"resource"`
	Kind             string          `json:"kind"`
	ResourcePresent  bool            `json:"resource_present"`
	Remaining        *int64          `json:"remaining"`
	RemainingValid   bool            `json:"remaining_valid"`
	RemainingPresent bool            `json:"remaining_present"`
	Reset            *int64          `json:"reset"`
	ResetPresent     bool            `json:"reset_present"`
	Acquisition      string          `json:"acquisition"`
	RequestsTotal    json.RawMessage `json:"requests_total"`
}

func githubObservationLogs(t *testing.T, b *githubLogBuffer) []githubExchangeLog {
	t.Helper()
	var records []githubExchangeLog
	decoder := json.NewDecoder(strings.NewReader(b.String()))
	for {
		var record githubExchangeLog
		if err := decoder.Decode(&record); err == io.EOF {
			return records
		} else if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
}

func githubObservationAcquisitions(t *testing.T, logs *githubLogBuffer, acquisition string) int {
	t.Helper()
	var count int
	for _, record := range githubObservationLogs(t, logs) {
		if record.Acquisition == acquisition {
			count++
		}
	}
	return count
}

func TestGithubObservationAllClientPaths(t *testing.T) {
	const sentinel = "secret-observation-sentinel"
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-Ratelimit-Resource", "core")
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.Header().Set("X-Ratelimit-Reset", "1792657504")
		switch r.URL.Path {
		case "/user/repos":
			if r.URL.Query().Get("page") == "1" {
				rows := make([]string, perPage)
				for i := range rows {
					rows[i] = fmt.Sprintf(`{"id":%d,"full_name":"owner/repo%d","description":%q}`, i+1, i, sentinel)
				}
				_, _ = fmt.Fprint(w, "["+strings.Join(rows, ",")+"]")
			} else {
				_, _ = fmt.Fprint(w, "[]")
			}
		case "/repos/owner/old":
			http.Redirect(w, r, "/repositories/1?private="+sentinel, http.StatusMovedPermanently)
		case "/repositories/1", "/repos/owner/current":
			_, _ = fmt.Fprint(w, `{"id":1,"full_name":"owner/current","permissions":{"pull":true}}`)
		case "/user":
			_, _ = fmt.Fprint(w, `{"login":"operator"}`)
		case "/users/operator/keys", "/users/operator/ssh_signing_keys", "/repositories/1/branches":
			w.Header().Del("X-Ratelimit-Remaining")
			w.Header().Del("X-Ratelimit-Reset")
			w.Header().Del("X-Ratelimit-Resource")
			_, _ = fmt.Fprint(w, "[]")
		case "/login/device/code":
			_, _ = fmt.Fprintf(w, `{"device_code":%q,"user_code":%q,"verification_uri":%q}`, sentinel, sentinel, "https://example.invalid/"+sentinel)
		case "/login/oauth/access_token":
			_, _ = fmt.Fprintf(w, `{"access_token":%q}`, sentinel)
		default:
			t.Errorf("unexpected upstream call %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	logger, logs := githubObservationLogger()
	shared := server.Client()
	originalTransport := shared.Transport
	a := &API{GithubAPI: server.URL, GithubWeb: server.URL, Client: shared, Logger: logger}
	ctx := context.WithValue(t.Context(), githubPrincipalKey{}, githubPrincipal{connection: 7, revision: 3})
	g, second := a.gitHub(), a.gitHub()
	if g.client == shared || second.client == shared || shared.Transport != originalTransport {
		t.Fatal("GitHub observation mutated or reused the shared client")
	}
	repos, err := g.repositories(ctx, sentinel)
	if err != nil || len(repos) != perPage {
		t.Fatalf("catalog: %d rows, %v", len(repos), err)
	}
	if repo, found, err := second.repository(ctx, sentinel, "owner/old"); err != nil || !found || repo.ID != 1 {
		t.Fatalf("redirect metadata: %+v, %v, %v", repo, found, err)
	}
	if login, err := second.login(ctx, sentinel); err != nil || login != "operator" {
		t.Fatalf("login: %q, %v", login, err)
	}
	if capability, err := g.probeCredential(githubProjectContext(t.Context(), 9), sentinel, "owner/current"); err != nil || !capability.Valid || !capability.Read {
		t.Fatalf("credential probe: %+v, %v", capability, err)
	}
	for _, kind := range []string{"keys", "ssh_signing_keys"} {
		if _, err := second.publicSSHKeys(t.Context(), "operator", kind); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.startDevice(t.Context(), sentinel); err != nil {
		t.Fatal(err)
	}
	if token, _, err := second.deviceToken(t.Context(), sentinel, sentinel); err != nil || token != sentinel {
		t.Fatalf("device token: %q, %v", token, err)
	}
	if _, _, status, err := g.getRaw(ctx, sentinel, "/repositories/1/branches?secret="+sentinel); err != nil || status != http.StatusOK {
		t.Fatalf("revision: %d, %v", status, err)
	}
	want := map[githubOperation]uint64{githubCatalog: 2, githubMetadata: 3, githubCredential: 2, githubSSH: 2, githubOAuth: 2, githubRevisions: 1}
	for op := githubOther; op < githubOperationCount; op++ {
		if got := a.githubRequests[op].Load(); got != want[op] {
			t.Errorf("%s attempts = %d, want %d", op, got, want[op])
		}
	}
	if got := calls.Load(); got != 12 || a.githubRequestTotal() != 12 {
		t.Fatalf("upstream = %d, observed = %d, want exactly 12", got, a.githubRequestTotal())
	}
	// The same shared client also serves nodes and other providers. Its calls
	// must not enter the GitHub counters even when the endpoint shape matches.
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/user", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := a.upstream().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if a.githubRequestTotal() != 12 || calls.Load() != 13 {
		t.Fatal("unrelated traffic entered GitHub counters")
	}
	var exchanges, summaries int
	for _, record := range githubObservationLogs(t, logs) {
		if record.Message == "GitHub acquisition completed" {
			summaries++
			var totals map[string]uint64
			if err := json.Unmarshal(record.RequestsTotal, &totals); err != nil {
				t.Fatal(err)
			}
			if totals["catalog"] != 2 || (record.Acquisition == "repository_metadata" && totals["repository_metadata"] != 2) {
				t.Fatalf("summary is not cumulative: %+v", totals)
			}
			continue
		}
		exchanges++
		if record.Failed || record.Status == 0 {
			t.Fatalf("missing exchange status: %+v", record)
		}
		switch record.Operation {
		case "public_ssh_keys", "revisions_snapshots":
			if record.RemainingPresent || record.Remaining != nil || record.ResetPresent || record.Reset != nil || record.ResourcePresent {
				t.Fatalf("absent headers reported as zero: %+v", record)
			}
		default:
			if !record.RemainingPresent || !record.RemainingValid || record.Remaining == nil || !record.ResetPresent || record.Reset == nil || *record.Reset != 1792657504 || !record.ResourcePresent {
				t.Fatalf("missing observed budget: %+v", record)
			}
			if *record.Remaining != 0 {
				t.Fatalf("zero budget not preserved: %+v", record)
			}
		}
		switch {
		case record.ProjectID == 9:
			if record.Principal != "project" {
				t.Fatalf("project attribution: %+v", record)
			}
		case record.Operation == "public_ssh_keys" || record.Operation == "oauth":
			if record.Principal != "anonymous" || record.Instance == "" || record.ConnectionID != 0 {
				t.Fatalf("anonymous attribution: %+v", record)
			}
		case record.ConnectionID != 7 || record.Revision != 3 || record.Principal != "connection":
			t.Fatalf("account attribution: %+v", record)
		}
	}
	if exchanges != 12 || summaries != 2 {
		t.Fatalf("logs: exchanges=%d summaries=%d", exchanges, summaries)
	}
	digest := sha256.Sum256([]byte(sentinel))
	for _, secret := range []string{sentinel, hex.EncodeToString(digest[:]), server.URL, "owner/old", "owner/current"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("GitHub diagnostics leaked %q", secret)
		}
	}
}

func TestGithubObservationFailureAndSharedConcurrentTotals(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Ratelimit-Resource", "arbitrary-secret-resource")
		w.Header().Set("X-Ratelimit-Remaining", "arbitrary-secret-remaining")
		_, _ = fmt.Fprint(w, `{}`)
	}))
	logger, logs := githubObservationLogger()
	a := &API{GithubAPI: server.URL, Client: server.Client(), Logger: logger}
	const workers = 8
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			if _, _, _, err := a.gitHub().getRaw(t.Context(), "private-token", "/unbounded-secret-path?token=private-token"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	server.Close()
	if _, _, _, err := a.gitHub().getRaw(t.Context(), "private-token", "/failed-secret-path"); err == nil {
		t.Fatal("closed loopback server unexpectedly answered")
	}
	if got := a.githubRequests[githubOther].Load(); got != workers+1 {
		t.Fatalf("concurrent and failed exchanges = %d, want %d", got, workers+1)
	}
	records := githubObservationLogs(t, logs)
	if len(records) != workers+1 || !records[workers].Failed || records[workers].Status != 0 {
		t.Fatalf("failed exchange not observed once: %+v", records)
	}
	for _, record := range records[:workers] {
		if record.Resource != "unknown" || !record.ResourcePresent || !record.RemainingPresent || record.RemainingValid || record.Remaining != nil {
			t.Fatalf("invalid header facts: %+v", record)
		}
	}
	for _, secret := range []string{"arbitrary-secret", "unbounded-secret", "failed-secret", "private-token", server.URL} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("diagnostics leaked %q", secret)
		}
	}
}

func TestGithubObservationPauseTransitions(t *testing.T) {
	logger, logs := githubObservationLogger()
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	a := &API{Logger: logger, Now: func() time.Time { return now }}
	scope := githubAccountScope(catalogConnection{Provider: projectidentity.GitHub, ID: 4, Revision: 2})
	for _, retry := range []string{"60", "1", "120"} {
		if limit := a.observeGithub(scope, githubCore, http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {retry}}, http.StatusForbidden, nil); limit == nil || limit.Kind != "primary" {
			t.Fatalf("primary throttle not observed: %+v", limit)
		}
	}
	if records := githubObservationLogs(t, logs); len(records) != 2 {
		t.Fatalf("pause logs = %d, want initial and extension only", len(records))
	}
}

func TestGithubObservationOperationLabels(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         githubOperation
	}{
		{http.MethodGet, "/api/v3/user/repos?page=2", githubCatalog},
		{http.MethodGet, "/api/v3/repos/owner/name", githubMetadata},
		{http.MethodGet, "/api/v3/repositories/17", githubMetadata},
		{http.MethodGet, "/api/v3/repositories/17/git/ref/heads/main", githubRevisions},
		{http.MethodGet, "/api/v3/repos/owner/name/commits/main", githubRevisions},
		{http.MethodGet, "/api/v3/repos/owner/name/tags", githubRevisions},
		{http.MethodGet, "/api/v3/repos/owner/name/branches", githubRevisions},
		{http.MethodGet, "/api/v3/user", githubCredential},
		{http.MethodGet, "/api/v3/users/login/keys", githubSSH},
		{http.MethodGet, "/api/v3/users/login/ssh_signing_keys", githubSSH},
		{http.MethodPost, "/login/device/code", githubOAuth},
		{http.MethodPost, "/login/oauth/access_token", githubOAuth},
		{http.MethodDelete, "/api/v3/repos/owner/name", githubOther},
		{http.MethodGet, "/api/v3/arbitrary/private/path", githubOther},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			r, err := http.NewRequestWithContext(t.Context(), tc.method, "https://enterprise.invalid"+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := githubRequestOperation(r, "https://enterprise.invalid/api/v3", "https://enterprise.invalid"); got != tc.want {
				t.Fatalf("operation = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestGithubObservationPrefixedOAuth(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/deploy/login/device/code":
			_, _ = fmt.Fprint(w, `{"device_code":"secret-device","user_code":"secret-code","verification_uri":"https://example.invalid/secret-url"}`)
		case "/deploy/login/oauth/access_token":
			_, _ = fmt.Fprint(w, `{"access_token":"secret-token"}`)
		default:
			t.Errorf("unexpected OAuth path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	logger, logs := githubObservationLogger()
	a := &API{GithubAPI: server.URL + "/deploy/api/v3", GithubWeb: server.URL + "/deploy", Client: server.Client(), Logger: logger}
	if _, err := a.gitHub().startDevice(t.Context(), "secret-client"); err != nil {
		t.Fatal(err)
	}
	if token, _, err := a.gitHub().deviceToken(t.Context(), "secret-client", "secret-device"); err != nil || token != "secret-token" {
		t.Fatalf("device completion: %q, %v", token, err)
	}
	if calls.Load() != 2 || a.githubRequests[githubOAuth].Load() != 2 || a.githubRequestTotal() != 2 {
		t.Fatalf("prefixed OAuth calls = %d, OAuth attempts = %d, total = %d", calls.Load(), a.githubRequests[githubOAuth].Load(), a.githubRequestTotal())
	}
	for _, record := range githubObservationLogs(t, logs) {
		if record.Operation != "oauth" {
			t.Fatalf("prefixed OAuth mislabeled: %+v", record)
		}
	}
	for _, secret := range []string{"secret-", server.URL, "/deploy"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("OAuth diagnostics leaked %q", secret)
		}
	}
	for _, target := range []string{
		"https://other.invalid/deploy/login/device/code",
		server.URL + "/deployment/login/device/code",
		server.URL + "/login/oauth/access_token",
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := githubRequestOperation(request, a.GithubAPI, a.GithubWeb); got != githubOther {
			t.Fatalf("foreign origin or deployment classified as %s", got)
		}
	}
}

func TestGithubObservationScopedBackoffIntegration(t *testing.T) {
	const token = "private-scoped-observation-token"
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/user/repos":
			w.Header().Set("X-Ratelimit-Resource", "core")
			w.Header().Set("X-Ratelimit-Remaining", "0")
			w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(now.Add(time.Minute).Unix()))
			_, _ = fmt.Fprint(w, `[]`)
		case "/repositories/1":
			_, _ = fmt.Fprint(w, `{"id":1,"full_name":"owner/repo"}`)
		default:
			t.Errorf("unexpected scoped request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	a := catalogAPI(t)
	a.GithubAPI, a.Client = server.URL, server.Client()
	a.Now = func() time.Time { return now }
	logger, logs := githubObservationLogger()
	a.Logger = logger
	link, err := a.Store.SaveGithub(t.Context(), 0, store.GithubPAT, token, "operator", "account")
	if err != nil {
		t.Fatal(err)
	}
	g := a.githubScoped(githubAccountScope(catalogConnection{Provider: projectidentity.GitHub, Instance: GithubWeb, ID: link.ID, Revision: link.Revision}))
	if repos, err := g.repositories(t.Context(), token); err != nil || len(repos) != 0 {
		t.Fatalf("valid final-budget catalog: %+v, %v", repos, err)
	}
	if _, err := g.repositories(t.Context(), token); err == nil {
		t.Fatal("REST pause did not gate the next catalog")
	}
	id := int64(1)
	project, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "owner/repo", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.SetProjectCredential(t.Context(), token, store.ProjectCredentialMeta{ProjectID: project.ProjectID, Valid: true, Read: true}); err != nil {
		t.Fatal(err)
	}
	pat := a.githubScoped(githubProjectScope(project, token))
	if repo, found, err := pat.repositoryByID(t.Context(), token, id); err != nil || !found || repo.ID != id {
		t.Fatalf("account pause blocked independent project credential: %+v, %v, %v", repo, found, err)
	}
	if calls.Load() != 2 || a.githubRequestTotal() != 2 || a.githubRequests[githubCatalog].Load() != 1 || a.githubRequests[githubMetadata].Load() != 1 {
		t.Fatalf("gated request counted or diagnostics added calls: upstream=%d observed=%d", calls.Load(), a.githubRequestTotal())
	}
	var catalogSummaries, pauses, exchanges int
	for _, record := range githubObservationLogs(t, logs) {
		switch record.Message {
		case "GitHub acquisition completed":
			if record.Acquisition == "catalog" {
				catalogSummaries++
			}
		case "GitHub acquisition pause extended":
			pauses++
			if record.Resource != "core" || record.Kind != "primary" || record.ConnectionID != link.ID || record.Revision != link.Revision || record.ProjectID != 0 {
				t.Fatalf("pause lost resource or safe identity: %+v", record)
			}
		case "GitHub HTTP exchange":
			exchanges++
			if record.Operation == "repository_metadata" {
				if record.Principal != "project" || record.ProjectID != project.ProjectID || record.ConnectionID != 0 {
					t.Fatalf("scoped project attribution: %+v", record)
				}
			} else if record.Principal != "connection" || record.ConnectionID != link.ID || record.Revision != link.Revision || record.ProjectID != 0 {
				t.Fatalf("scoped account attribution: %+v", record)
			}
		}
	}
	if catalogSummaries != 1 || pauses != 1 || exchanges != 2 {
		t.Fatalf("gated work logged as acquisition: catalogs=%d pauses=%d exchanges=%d", catalogSummaries, pauses, exchanges)
	}
	digest := sha256.Sum256([]byte(token))
	for _, secret := range []string{token, hex.EncodeToString(digest[:]), server.URL} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("scoped diagnostics leaked %q", secret)
		}
	}
}

func TestGithubObservationAnonymousGateLeavesOAuthObserved(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/users/operator/keys":
			w.Header().Set("Retry-After", "60")
			w.Header().Set("X-Ratelimit-Resource", "core")
			w.Header().Set("X-Ratelimit-Remaining", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprint(w, `{"message":"secondary rate limit"}`)
		case "/login/device/code":
			_, _ = fmt.Fprint(w, `{"device_code":"private-device-code","user_code":"private-user-code","verification_uri":"https://example.invalid/private"}`)
		case "/login/oauth/access_token":
			_, _ = fmt.Fprint(w, `{"access_token":"private-oauth-token"}`)
		default:
			t.Errorf("unexpected anonymous or OAuth request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	logger, logs := githubObservationLogger()
	a := &API{GithubAPI: server.URL, GithubWeb: server.URL, Client: server.Client(), Logger: logger}
	g := a.githubScoped(credentialScope{kind: "anonymous", instance: server.URL})
	var limited *githubRateLimit
	if _, err := g.publicSSHKeys(t.Context(), "operator", "keys"); !errors.As(err, &limited) || limited.Kind != "secondary" {
		t.Fatalf("anonymous throttle was not returned: %v", err)
	}
	if _, err := g.publicSSHKeys(t.Context(), "operator", "ssh_signing_keys"); !errors.As(err, &limited) {
		t.Fatalf("anonymous pause did not gate the next SSH read: %v", err)
	}
	if calls.Load() != 1 || a.githubRequests[githubSSH].Load() != 1 {
		t.Fatalf("anonymous precondition: upstream=%d observed=%d", calls.Load(), a.githubRequests[githubSSH].Load())
	}
	if _, err := a.gitHub().startDevice(t.Context(), "private-client-id"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.gitHub().deviceToken(t.Context(), "private-client-id", "private-device-code"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || a.githubRequestTotal() != 3 || a.githubRequests[githubSSH].Load() != 1 || a.githubRequests[githubOAuth].Load() != 2 {
		t.Fatalf("gate or OAuth observation lost: upstream=%d observed=%d", calls.Load(), a.githubRequestTotal())
	}
	var pauses, exchanges int
	for _, record := range githubObservationLogs(t, logs) {
		switch record.Message {
		case "GitHub HTTP exchange":
			exchanges++
			if record.Principal != "anonymous" || record.ConnectionID != 0 || record.ProjectID != 0 || record.Instance == "" {
				t.Fatalf("anonymous exchange attributed to an account: %+v", record)
			}
		case "GitHub acquisition pause extended":
			pauses++
			if record.Kind != "secondary" || record.Resource != "core" || record.ConnectionID != 0 || record.ProjectID != 0 {
				t.Fatalf("anonymous secondary pause lost classification: %+v", record)
			}
		default:
			t.Fatalf("gated SSH or OAuth emitted an acquisition summary: %+v", record)
		}
	}
	if exchanges != 3 || pauses != 1 || strings.Contains(logs.String(), "private-") || strings.Contains(logs.String(), server.URL) {
		t.Fatalf("anonymous gate diagnostics counts or redaction failed: exchanges=%d pauses=%d", exchanges, pauses)
	}
}
