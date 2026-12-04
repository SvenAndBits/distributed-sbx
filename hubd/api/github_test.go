package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

// A GitHub, in the only two shapes the hub asks about: who a token belongs to,
// and what that account can push to.
func newGithub(t *testing.T, accept string) *httptest.Server {
	t.Helper()

	return newGithubAnswer(t, accept, []map[string]any{
		{
			"id": 101, "full_name": "Oldco/distributed", "description": "this",
			"pushed_at": "2026-07-29T12:00:00Z", "private": false, "default_branch": "develop",
		},
		// No description and never pushed to, which is a real repository and
		// a shape the hub has to survive.
		{
			"id": 102, "full_name": "Oldco/empty", "description": nil, "private": true,
		},
	})
}

func newGithubAnswer(t *testing.T, accept string, repositories any) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accept {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		write(t, w, map[string]string{"login": "an-operator"})
	})
	mux.HandleFunc("GET /user/repos", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accept {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		write(t, w, repositories)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server
}

func write(t *testing.T, w http.ResponseWriter, payload any) {
	t.Helper()

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Errorf("encode GitHub's answer: %v", err)
	}
}

func TestLinkingGithubNamesTheAccountAndKeepsIt(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithub(t, "ghp_good").URL)

	var linked api.GithubState
	h.call(http.MethodPut, "/api/github",
		map[string]string{"token": "  ghp_good  "}, http.StatusOK, &linked)

	if !linked.Linked || len(linked.Connections) != 1 || linked.Connections[0].Login != "an-operator" {
		t.Fatalf("linked as %+v", linked)
	}

	var state api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)

	if !state.Linked || state.Connections[0].Login != "an-operator" {
		t.Fatalf("state is %+v", state)
	}

	// Which way it was linked, because undoing it is a different errand for a
	// pasted token than for an authorization.
	if state.Connections[0].Kind != "pat" {
		t.Fatalf("linked as kind %q, want pat", state.Connections[0].Kind)
	}
}

// The token is never handed back. What the operator needs to know is which
// account the hub is acting as, and that it can be replaced.
func TestTheStoredGithubTokenNeverComesBack(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithub(t, "ghp_secret").URL)
	h.call(http.MethodPut, "/api/github",
		map[string]string{"token": "ghp_secret"}, http.StatusOK, nil)

	response := h.raw(http.MethodGet, "/api/github", nil)
	defer func() { _ = response.Body.Close() }()

	var raw map[string]json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&raw); err != nil {
		t.Fatalf("decode: %v", err)
	}

	for field, value := range raw {
		if string(value) == `"ghp_secret"` {
			t.Fatalf("the token came back as %q", field)
		}
	}
}

// A token GitHub refuses is the operator's problem — one to replace — so it is
// a 400 and it is never stored.
func TestATokenGithubRefusesIsNotKept(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithub(t, "ghp_good").URL)

	h.call(http.MethodPut, "/api/github",
		map[string]string{"token": "ghp_wrong"}, http.StatusBadRequest, nil)

	var state api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)

	if state.Linked {
		t.Fatal("a refused token was linked anyway")
	}
}

func TestAnEmptyGithubTokenIsRefusedBeforeGithubIsAsked(t *testing.T) {
	t.Parallel()

	// No GitHub at all: reaching one would be the failure this test is about.
	h := newHub(t, "http://127.0.0.1:1")
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "   "},
		http.StatusBadRequest, nil)
}

// A GitHub that said nothing is nobody's problem to fix, so it is a 502 rather
// than a 400 that reads as "your token is wrong".
func TestAGithubThatIsNotThereIsABadGateway(t *testing.T) {
	t.Parallel()

	h := newHub(t, "http://127.0.0.1:1")
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"},
		http.StatusBadGateway, nil)
}

func TestTheRepositoryListNeedsAnAccount(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithub(t, "ghp_good").URL)
	var catalog api.Catalog
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, &catalog)
	if catalog.State != "no-connections" {
		t.Fatalf("catalog: %+v", catalog)
	}
}

func TestTheRepositoriesComeBackAsTheHubShowsThem(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithub(t, "ghp_good").URL)
	h.call(http.MethodPut, "/api/github",
		map[string]string{"token": "ghp_good"}, http.StatusOK, nil)

	var catalog api.Catalog
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, &catalog)
	listed := catalog.Repositories

	want := []api.Repository{
		{ID: 101, FullName: "Oldco/distributed", Description: "this", PushedAt: "2026-07-29T12:00:00Z", Private: false, DefaultBranch: "develop"},
		{ID: 102, FullName: "Oldco/empty", Description: "", PushedAt: "", Private: true},
	}

	if len(listed) != len(want) {
		t.Fatalf("listed %+v", listed)
	}
	for i, repo := range listed {
		activity := ""
		if repo.ActivityAt != nil {
			activity = *repo.ActivityAt
		}
		if repo.ProjectID <= 0 || repo.UpstreamID == nil || *repo.UpstreamID != want[i].ID || repo.Namespace != want[i].FullName || repo.Description != want[i].Description || activity != want[i].PushedAt || repo.Private != want[i].Private || repo.DefaultBranch != want[i].DefaultBranch {
			t.Fatalf("repository %d is %+v, want %+v", i, repo, want[i])
		}
	}
}

// A repository with no name or no id is the one answer the listing refuses:
// the name is what a project is called here, so a nameless one would be a row
// nothing on any screen could open, star or check out; and the id is how a
// project GitHub moved is recognised, so one without it would be a project
// that loses everything the day it moves.
func TestARepositoryWithoutANameOrAnIDIsRefused(t *testing.T) {
	t.Parallel()

	for _, repository := range []map[string]any{
		{"id": 101, "description": "nameless"},
		{"full_name": "Oldco/distributed", "description": "no id"},
	} {
		gitHub := newGithubAnswer(t, "ghp_good", []map[string]any{repository})
		h := newHub(t, gitHub.URL)
		h.call(http.MethodPut, "/api/github",
			map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
		var catalog api.Catalog
		h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, &catalog)
		if catalog.State != "failed" || len(catalog.Errors) != 1 {
			t.Fatalf("catalog: %+v", catalog)
		}
	}
}

func TestUnlinkingLeavesNoAccount(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithub(t, "ghp_good").URL)
	h.call(http.MethodPut, "/api/github",
		map[string]string{"token": "ghp_good"}, http.StatusOK, nil)

	h.call(http.MethodDelete, "/api/github/1", nil, http.StatusNoContent, nil)

	var state api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)

	if state.Linked {
		t.Fatalf("still linked as %+v", state)
	}

	var catalog api.Catalog
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, &catalog)
	if catalog.State != "no-connections" {
		t.Fatalf("catalog: %+v", catalog)
	}
}

func TestRepositoryCatalogIncludesAllPages(t *testing.T) {
	t.Parallel()
	const repositoryCount = 205
	gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghp_good" {
			t.Error("missing GitHub bearer token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/user" {
			write(t, w, map[string]string{"login": "an-operator"})
			return
		}
		if r.URL.Path != "/user/repos" || r.URL.Query().Get("per_page") != "100" || r.URL.Query().Get("affiliation") != "owner,collaborator,organization_member" {
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil || page < 1 || page > 3 {
			t.Errorf("unexpected page %q", r.URL.Query().Get("page"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		repositories := make([]map[string]any, 0)
		for i := (page - 1) * 100; i < min(page*100, repositoryCount); i++ {
			repositories = append(repositories, map[string]any{"id": i + 1, "full_name": fmt.Sprintf("owner/repo-%03d", i), "default_branch": "develop"})
		}
		write(t, w, repositories)
	}))
	t.Cleanup(gitHub.Close)
	h := newHub(t, gitHub.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	var catalog api.Catalog
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, &catalog)
	listed := catalog.Repositories
	if len(listed) != repositoryCount {
		t.Fatalf("listed %d repositories, want %d", len(listed), repositoryCount)
	}
	for i, repo := range listed {
		if repo.UpstreamID == nil || *repo.UpstreamID != int64(i+1) || repo.DefaultBranch != "develop" {
			t.Fatalf("repository %d: %+v", i, repo)
		}
	}
}
