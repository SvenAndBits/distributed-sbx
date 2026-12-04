package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestGithubResponseErrorDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
		truncated        bool
		refused, shared  bool
	}{
		{name: "token refusal", status: http.StatusUnauthorized, body: "private body", want: "GitHub returned HTTP 401 about /repos/acme/api", refused: true, shared: true},
		{name: "repository refusal", status: http.StatusForbidden, want: "GitHub returned HTTP 403 about /repos/acme/api", refused: true},
		{name: "server failure", status: http.StatusInternalServerError, want: "GitHub returned HTTP 500 about /repos/acme/api", shared: true},
		{name: "truncated read", status: http.StatusOK, body: "{", truncated: true, want: "read GitHub response: unexpected EOF", shared: true},
		{name: "malformed JSON", status: http.StatusOK, body: "{", want: "decode GitHub response: unexpected end of JSON input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/api" || r.Header.Get("Authorization") != "Bearer test-token" {
					t.Errorf("unexpected request: %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
				}
				if tc.truncated {
					w.Header().Set("Content-Length", "10")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			g := github{api: server.URL, client: server.Client()}
			_, found, err := g.repository(t.Context(), "test-token", "acme/api")
			if found || err == nil || !strings.HasSuffix(err.Error(), tc.want) || strings.Contains(err.Error(), "private body") {
				t.Fatalf("lookup = found %v, error %v, want %q", found, err, tc.want)
			}
			if errors.Is(err, errGithubRefused) != tc.refused || errors.Is(err, errGithubUnanswering) != tc.shared {
				t.Fatalf("sentinel identity changed: %v", err)
			}
			if tc.truncated && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("read cause lost: %v", err)
			}
			if tc.name == "malformed JSON" {
				var syntax *json.SyntaxError
				if !errors.As(err, &syntax) {
					t.Fatalf("decode cause lost: %v", err)
				}
			}
		})
	}
}

func TestGithubStatusHTTPResourcePauses(t *testing.T) {
	for _, tc := range []struct {
		name, resource, kind string
		status               int
		body                 string
		deadlineKnown        bool
	}{
		{"REST primary", "core", "primary", 403, `{"message":"API rate limit exceeded"}`, true},
		{"shared secondary", "shared", "secondary", 429, `{"message":"secondary rate limit"}`, true},
		{"unknown deadline", "unknown", "unknown", 429, `{}`, false},
		{"permission denied", "", "", 403, `{"message":"Resource not accessible"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := catalogAPI(t)
			start := time.Date(2026, 10, 22, 16, 0, 0, 0, time.UTC)
			var clock atomic.Int64
			clock.Store(start.Unix())
			a.Now = func() time.Time { return time.Unix(clock.Load(), 0).UTC() }
			if _, err := a.Store.SaveGithub(t.Context(), 0, store.GithubPAT, "private-token-sentinel", "octo", "Gitii"); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			var recovered atomic.Bool
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer private-token-sentinel" {
					t.Error("credential precondition failed")
				}
				if recovered.Load() {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				if tc.kind == "primary" {
					w.Header().Set("X-Ratelimit-Remaining", "0")
					w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(start.Add(time.Minute).Unix()))
				}
				if tc.kind == "secondary" {
					w.Header().Set("Retry-After", "60")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(upstream.Close)
			a.GithubAPI = upstream.URL
			hub := httptest.NewServer(a.OperatorHandler())
			t.Cleanup(hub.Close)
			get := func(path string, value any) {
				t.Helper()
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, hub.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				r, err := http.DefaultClient.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := r.Body.Close(); err != nil {
						t.Error(err)
					}
				}()
				if r.StatusCode != http.StatusOK {
					t.Fatalf("%s: HTTP %d", path, r.StatusCode)
				}
				if err := json.NewDecoder(r.Body).Decode(value); err != nil {
					t.Fatal(err)
				}
			}
			var before GithubState
			get("/api/github", &before)
			if !before.Linked || len(before.Connections) != 1 || before.Connections[0].Pauses == nil || len(before.Connections[0].Pauses) != 0 || calls.Load() != 0 {
				t.Fatalf("healthy status made a request or omitted metadata: %+v calls=%d", before, calls.Load())
			}
			var catalog Catalog
			get("/api/repositories", &catalog)
			if calls.Load() != 1 {
				t.Fatalf("acquisition count = %d", calls.Load())
			}
			var state GithubState
			get("/api/github", &state)
			get("/api/github", &state)
			if calls.Load() != 1 {
				t.Fatal("status reads contacted GitHub")
			}
			pauses := state.Connections[0].Pauses
			if tc.kind == "" {
				if len(pauses) != 0 || len(catalog.Errors) != 1 || catalog.Errors[0].RateLimit != nil {
					t.Fatalf("permission denial became a pause: %+v %+v", state, catalog)
				}
				return
			}
			want := GithubPause{Resource: tc.resource, Kind: tc.kind, RetryAt: start.Add(time.Minute), DeadlineKnown: tc.deadlineKnown}
			if !reflect.DeepEqual(pauses, []GithubPause{want}) {
				t.Fatalf("pause = %+v, want %+v", pauses, want)
			}
			get("/api/repositories", &catalog)
			if len(catalog.Errors) != 1 || catalog.Errors[0].RateLimit == nil || *catalog.Errors[0].RateLimit != want || calls.Load() != 1 {
				t.Fatalf("catalog lost pause facts or bypassed gate: %+v calls=%d", catalog, calls.Load())
			}
			recovered.Store(true)
			clock.Store(start.Add(time.Minute).Unix())
			count := calls.Load()
			get("/api/github", &state)
			if len(state.Connections[0].Pauses) != 0 || calls.Load() != count {
				t.Fatal("expired pause retained or expiry status contacted GitHub")
			}
			get("/api/repositories", &catalog)
			if catalog.State != "ready" || len(catalog.Errors) != 0 || calls.Load() != count+1 {
				t.Fatalf("fresh recovery failed: %+v calls=%d", catalog, calls.Load())
			}
		})
	}
}

func TestGithubStatusReportsConcurrentResourcesAndFencesReplacement(t *testing.T) {
	a := catalogAPI(t)
	link, err := a.Store.SaveGithub(t.Context(), 0, store.GithubPAT, "token", "octo", "Gitii")
	if err != nil {
		t.Fatal(err)
	}
	scope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: link.ID, Revision: link.Revision})
	if limit := a.observeGithub(scope, githubCore, http.Header{"X-Ratelimit-Remaining": {"0"}}, 403, nil); limit == nil {
		t.Fatal("primary exhaustion did not establish a pause")
	}
	if limit := a.observeGithub(scope, githubCore, http.Header{"Retry-After": {"120"}}, 429, nil); limit == nil {
		t.Fatal("secondary throttle did not establish a pause")
	}
	state, err := a.state(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Connections[0].Pauses) != 2 {
		t.Fatalf("lost simultaneous budgets: %+v", state)
	}
	if _, err := a.Store.SaveGithub(t.Context(), link.ID, store.GithubPAT, "replacement", link.Login, link.Name); err != nil {
		t.Fatal(err)
	}
	state, err = a.state(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Connections[0].Pauses) != 0 {
		t.Fatal("replacement inherited old pauses")
	}
}

func TestGithubStatusKeepsUnknownResourceAndDeadlineProvenance(t *testing.T) {
	a := catalogAPI(t)
	now := time.Now()
	a.Now = func() time.Time { return now }
	scope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: 1, Revision: 1})
	limit := a.observeGithub(scope, githubCore, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Resource": {"search"}}, 403, nil)
	want := *githubPauseFact(limit)
	if want.Resource != "unknown" || want.Kind != "primary" || want.DeadlineKnown {
		t.Fatalf("unknown provider resource or fallback relabelled: %+v", want)
	}
	if got := githubPauseFact(a.githubPause(scope)); *got != want {
		t.Fatalf("gate changed pause facts: %+v want %+v", got, want)
	}
	// A shorter unclassified response cannot relabel the retained secondary deadline.
	a.githubPauses = nil
	logger, logs := githubObservationLogger()
	a.Logger = logger
	if limit := a.observeGithub(scope, githubCore, http.Header{"Retry-After": {"120"}}, 429, nil); limit == nil {
		t.Fatal("secondary exhaustion did not establish a pause")
	}
	limit = a.observeGithub(scope, githubCore, nil, 429, nil)
	if got := githubPauseFact(limit); got.Kind != "secondary" || got.Resource != "shared" || !got.DeadlineKnown || !got.RetryAt.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("shorter unknown response changed retained facts: %+v", got)
	}
	records := githubObservationLogs(t, logs)
	if len(records) != 1 || records[0].Message != "GitHub acquisition pause extended" || records[0].Kind != "secondary" || records[0].Resource != githubCore {
		t.Fatalf("shorter response changed extension diagnostics: %+v", records)
	}
}
