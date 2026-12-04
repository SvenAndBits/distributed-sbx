package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestGithubBackoffClassificationAndDeadlines(t *testing.T) {
	rig := newGithubRig(t)
	scope := githubAccountScope(catalogConnection{projectidentity.GitHub, GithubWeb, 1, 1})
	for _, tc := range []struct {
		name       string
		status     int
		headers    http.Header
		body, kind string
	}{
		{"denial", 403, nil, `{"message":"Resource not accessible"}`, ""},
		{"secondary", 403, http.Header{"Retry-After": {"120"}, "X-Ratelimit-Remaining": {"10"}, "X-Ratelimit-Reset": {fmt.Sprint(rig.when.Add(24 * time.Hour).Unix())}}, "", "secondary"},
		{"secondary body", 403, nil, `{"message":"You have exceeded a secondary rate limit"}`, "secondary"},
		{"unknown", 429, http.Header{"X-Ratelimit-Reset": {fmt.Sprint(rig.when.Add(24 * time.Hour).Unix())}}, "", "unknown"},
		{"primary", 403, http.Header{"X-Ratelimit-Remaining": {"0"}}, "", "primary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig.api.githubPauses = nil
			limit := rig.api.observeGithub(scope, githubCore, tc.headers, tc.status, []byte(tc.body))
			if tc.kind == "" {
				if limit != nil || rig.api.githubPaused(scope) {
					t.Fatal("permission denial paused account")
				}
				return
			}
			if limit == nil || limit.Kind != tc.kind {
				t.Fatalf("classification: %+v", limit)
			}
			state := rig.api.githubPauses[scope]
			if tc.kind == "primary" {
				if !state.core.After(rig.when) || !state.shared.IsZero() {
					t.Fatalf("primary state: %+v", state)
				}
				return
			}
			want := rig.when.Add(time.Minute)
			if tc.name == "secondary" {
				want = rig.when.Add(2 * time.Minute)
			}
			if !state.shared.Equal(want) {
				t.Fatalf("deadline=%v want=%v", state.shared, want)
			}
			if !rig.api.githubPaused(scope) {
				t.Fatal("shared pause did not pause the account")
			}
		})
	}
	rig.api.githubPauses = nil
	for i := 0; i < 8; i++ {
		if rig.api.observeGithub(scope, githubCore, nil, 429, nil) == nil {
			t.Fatal("throttle not classified")
		}
		want := min(githubSecondaryInitial*time.Duration(1<<i), githubSecondaryMaximum)
		if deadline := rig.api.githubPauses[scope].shared; !deadline.Equal(rig.when.Add(want)) {
			t.Fatalf("fallback %d: %v", i, deadline)
		}
		rig.when = rig.when.Add(want)
		if rig.api.githubPaused(scope) {
			t.Fatal("deadline did not expire")
		}
	}
	if rig.api.observeGithub(scope, githubCore, nil, 200, nil) != nil {
		t.Fatal("recovery classified as throttle")
	}
	if rig.api.observeGithub(scope, githubCore, nil, 429, nil) == nil {
		t.Fatal("throttle not classified")
	}
	if !rig.api.githubPauses[scope].shared.Equal(rig.when.Add(time.Minute)) {
		t.Fatal("recovery did not reset fallback")
	}
	long := http.Header{"Retry-After": {"600"}}
	if rig.api.observeGithub(scope, githubCore, long, 429, nil) == nil {
		t.Fatal("long throttle not classified")
	}
	if rig.api.observeGithub(scope, githubCore, http.Header{"Retry-After": {"10"}}, 429, nil) == nil {
		t.Fatal("short throttle not classified")
	}
	if !rig.api.githubPauses[scope].shared.Equal(rig.when.Add(10 * time.Minute)) {
		t.Fatal("deadline shortened")
	}
}

func TestGithubBackoffLateRevisionDoesNotRecreatePause(t *testing.T) {
	rig := newGithubRig(t)
	link := addGithubConnection(t, rig, "old")
	old := githubAccountScope(catalogConnection{projectidentity.GitHub, GithubWeb, link.ID, link.Revision})
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	done := make(chan error, 1)
	go func() { _, err := rig.api.githubScoped(old).repositories(t.Context(), "old"); done <- err }()
	<-started
	replacement, err := rig.store.SaveGithub(t.Context(), link.ID, store.GithubPAT, "new", "octo", "")
	if err != nil {
		t.Fatal(err)
	}
	current := githubAccountScope(catalogConnection{projectidentity.GitHub, GithubWeb, link.ID, replacement.Revision})
	if rig.api.observeGithub(current, githubCore, http.Header{"Retry-After": {"120"}}, 429, nil) == nil {
		t.Fatal("current throttle not classified")
	}
	close(release)
	var limit *githubRateLimit
	if err := <-done; err == nil || errors.As(err, &limit) {
		t.Fatalf("old response was accepted: %v", err)
	}
	if _, found := rig.api.githubPauses[old]; found || !rig.api.githubPaused(current) {
		t.Fatal("late response corrupted revision fence")
	}
}

func TestGithubBackoffProjectCredentialsAreIndependentAndReplaced(t *testing.T) {
	rig := newGithubRig(t)
	projects := make([]store.Project, 2)
	for i, namespace := range []string{"acme/one", "acme/two"} {
		project, err := rig.store.Project(t.Context(), testProjectID(t, rig.store, namespace))
		if err != nil {
			t.Fatal(err)
		}
		projects[i] = project
		if _, err := rig.store.SetProjectCredential(t.Context(), "same-token", store.ProjectCredentialMeta{ProjectID: project.ProjectID, Valid: true, Read: true}); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/repos/acme/one" && r.Header.Get("Authorization") == "Bearer same-token" {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":42,"full_name":%q}`, r.URL.Path[len("/repos/"):])
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	if _, err := rig.api.projectRepository(t.Context(), projects[0]); err == nil {
		t.Fatal("throttle accepted")
	}
	if _, err := rig.api.projectRepository(t.Context(), projects[0]); err == nil || calls.Load() != 1 {
		t.Fatal("PAT pause ignored")
	}
	if _, err := rig.api.projectRepository(t.Context(), projects[1]); err != nil || calls.Load() != 2 {
		t.Fatal("another project inherited pause", err)
	}
	old := githubProjectScope(projects[0], "same-token")
	if _, err := rig.store.SetProjectCredential(t.Context(), "replacement", store.ProjectCredentialMeta{ProjectID: projects[0].ProjectID, Valid: true, Read: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.projectRepository(t.Context(), projects[0]); err != nil || calls.Load() != 3 {
		t.Fatal("replacement inherited pause", err)
	}
	if _, found := rig.api.githubPauses[old]; found {
		t.Fatal("old token digest retained")
	}
	if err := rig.store.ClearProjectCredential(t.Context(), projects[0].ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.projectRepository(t.Context(), projects[0]); err == nil || calls.Load() != 3 {
		t.Fatal("removed credential used")
	}
	for scope := range rig.api.githubPauses {
		if scope.kind == "project" && scope.id == projects[0].ProjectID {
			t.Fatal("removed project credential scope retained")
		}
	}
}

func TestGithubBackoffSharedGateAndFinalCatalogResponse(t *testing.T) {
	rig := newGithubRig(t)
	link := addGithubConnection(t, rig, "account")
	scope := githubAccountScope(catalogConnection{projectidentity.GitHub, GithubWeb, link.ID, link.Revision})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "60")
			w.Header().Set("X-Ratelimit-Remaining", "100")
			w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(rig.when.Add(24*time.Hour).Unix()))
			w.WriteHeader(http.StatusForbidden)
		case 2:
			w.Header().Set("X-Ratelimit-Remaining", "0")
			w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(rig.when.Add(time.Hour).Unix()))
			_, _ = w.Write([]byte(`[{"id":1,"full_name":"acme/api"}]`))
		default:
			t.Error("paused client sent another request")
		}
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	g := rig.api.githubScoped(scope)
	if _, err := g.repositories(t.Context(), "account"); err == nil {
		t.Fatal("secondary throttle accepted")
	}
	if _, err := g.repositories(t.Context(), "account"); err == nil || calls.Load() != 1 {
		t.Fatal("secondary gate did not stop REST")
	}
	rig.when = rig.when.Add(time.Minute)
	rows, err := g.repositories(t.Context(), "account")
	if err != nil || len(rows) != 1 || rows[0].ID != 1 {
		t.Fatalf("final-budget catalog discarded: %+v %v", rows, err)
	}
	if _, err := g.repositories(t.Context(), "account"); err == nil || calls.Load() != 2 {
		t.Fatal("final-budget response did not stop subsequent REST request")
	}
}

func TestGithubBackoffHeaderParsing(t *testing.T) {
	rig := newGithubRig(t)
	scope := githubAccountScope(catalogConnection{projectidentity.GitHub, GithubWeb, 1, 1})
	for _, tc := range []struct {
		name           string
		headers        http.Header
		kind, resource string
		delay          time.Duration
	}{
		{"route fallback", http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {fmt.Sprint(rig.when.Add(3 * time.Minute).Unix())}}, "primary", githubCore, 3 * time.Minute},
		{"resource header", http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Resource": {"core"}}, "primary", githubCore, githubRetryDefault},
		{"malformed", http.Header{"Retry-After": {"bad"}, "X-Ratelimit-Reset": {"bad"}}, "secondary", githubCore, time.Minute},
		{"date", http.Header{"Retry-After": {rig.when.Add(2 * time.Minute).Format(http.TimeFormat)}, "X-Ratelimit-Reset": {fmt.Sprint(rig.when.Add(time.Hour).Unix())}}, "secondary", githubCore, 2 * time.Minute},
		{"retry precedence", http.Header{"Retry-After": {"120"}, "X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {fmt.Sprint(rig.when.Add(time.Hour).Unix())}}, "primary", githubCore, 2 * time.Minute},
		{"past", http.Header{"Retry-After": {rig.when.Add(-time.Minute).Format(http.TimeFormat)}}, "secondary", githubCore, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig.api.githubPauses = nil
			limit := rig.api.observeGithub(scope, githubCore, tc.headers, 403, nil)
			if limit == nil || limit.Kind != tc.kind || limit.Resource != tc.resource {
				t.Fatalf("classification: %+v", limit)
			}
			s := rig.api.githubPauses[scope]
			deadline := s.shared
			if tc.kind == "primary" {
				deadline = s.core
			}
			if !deadline.Equal(rig.when.Add(tc.delay)) {
				t.Fatalf("deadline=%v want=%v", deadline, rig.when.Add(tc.delay))
			}
		})
	}
}

func TestGithubBackoffScopeCleanupUsesCurrentStoreNotAcquisitionSnapshots(t *testing.T) {
	for _, kind := range []string{"account", "project"} {
		t.Run(kind, func(t *testing.T) {
			rig := newGithubRig(t)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				_, _ = w.Write([]byte(`[]`))
			}))
			t.Cleanup(server.Close)
			rig.api.GithubAPI = server.URL
			var old, current credentialScope
			var remove func()
			var cleanup func()
			if kind == "account" {
				link := addGithubConnection(t, rig, "old-token")
				// Acquisition A reads revision 1 before B replaces the credential.
				credentials, err := rig.store.GithubCredentials(t.Context())
				if err != nil || len(credentials) != 1 {
					t.Fatal("account snapshot precondition", err)
				}
				old = githubAccountScope(catalogConnection{projectidentity.GitHub, GithubWeb, credentials[0].ID, credentials[0].Revision})
				replacement, err := rig.store.SaveGithub(t.Context(), link.ID, store.GithubPAT, "new-token", "octo", "")
				if err != nil {
					t.Fatal(err)
				}
				current = githubAccountScope(catalogConnection{projectidentity.GitHub, GithubWeb, replacement.ID, replacement.Revision})
				cleanup = func() {
					t.Helper()
					if err := rig.api.syncGithubAccountScopes(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				remove = func() {
					t.Helper()
					if err := rig.store.DeleteGithub(t.Context(), link.ID); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				project, err := rig.store.Project(t.Context(), testProjectID(t, rig.store, "acme/api"))
				if err != nil {
					t.Fatal(err)
				}
				meta := store.ProjectCredentialMeta{ProjectID: project.ProjectID, Valid: true, Read: true}
				if _, err := rig.store.SetProjectCredential(t.Context(), "old-token", meta); err != nil {
					t.Fatal(err)
				}
				// Acquisition A retains the old binding and exact token snapshot.
				token, present, err := rig.store.ProjectCredentialToken(t.Context(), project.ProjectID)
				if err != nil || !present || token != "old-token" {
					t.Fatal("PAT snapshot precondition", err)
				}
				old = githubProjectScope(project, token)
				if _, err := rig.store.SetProjectCredential(t.Context(), "new-token", meta); err != nil {
					t.Fatal(err)
				}
				if err := rig.store.RecordUpstreamID(t.Context(), project.ProjectID, 42); err != nil {
					t.Fatal(err)
				}
				replacement, err := rig.store.Project(t.Context(), project.ProjectID)
				if err != nil {
					t.Fatal(err)
				}
				current = githubProjectScope(replacement, "new-token")
				cleanup = func() {
					t.Helper()
					token, present, err := rig.api.githubProjectCredential(t.Context(), project.ProjectID)
					if err != nil || present && token != "new-token" {
						t.Fatal("cleanup did not read current PAT", err)
					}
				}
				remove = func() {
					t.Helper()
					if err := rig.store.ClearProjectCredential(t.Context(), project.ProjectID); err != nil {
						t.Fatal(err)
					}
				}
			}
			// B records the current credential's pause before A resumes cleanup.
			for _, scope := range []credentialScope{old, current} {
				if rig.api.observeGithub(scope, githubCore, http.Header{"Retry-After": {"600"}}, http.StatusTooManyRequests, nil) == nil {
					t.Fatal("pause precondition failed")
				}
			}
			cleanup()
			if _, retained := rig.api.githubPauses[old]; retained {
				t.Fatal("obsolete acquisition scope was not pruned")
			}
			if !rig.api.githubPaused(current) {
				t.Fatal("stale acquisition cleanup erased the current pause")
			}
			// A's stale client cannot undo B's pause either, and B remains gated.
			if _, err := rig.api.githubScoped(old).repositories(t.Context(), "old-token"); err == nil {
				t.Fatal("stale acquisition was accepted")
			}
			if _, err := rig.api.githubScoped(current).repositories(t.Context(), "new-token"); err == nil || calls.Load() != 0 {
				t.Fatal("current credential bypassed its pause")
			}
			if !rig.api.githubPaused(current) {
				t.Fatal("stale acquisition erased the current pause")
			}
			remove()
			cleanup()
			if len(rig.api.githubPauses) != 0 {
				t.Fatal("removed credential scopes were retained")
			}
		})
	}
}
