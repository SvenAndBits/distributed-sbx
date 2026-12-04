package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// Connection management stays in hubd. Real HTTP, TLS and SQLite exercise its
// boundaries here; no additional node or browser process participates in these operations.
func TestGitlabConnectionLifecycle(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/company/api/v4/user" {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		account, username := 42, "operator"
		switch r.Header.Get("PRIVATE-TOKEN") {
		case "first-token", "second-token":
		case "replacement-token":
			username = "renamed-user"
		case "other-account-token":
			account = 43
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":%d,"username":%q}`, account, username)
	}))
	t.Cleanup(upstream.Close)
	h := newHub(t, "")
	h.api.Client = upstream.Client()
	instance := upstream.URL + "/company"
	var state api.GitlabState
	h.call(http.MethodGet, "/api/gitlab", nil, http.StatusOK, &state)
	if state.Linked || state.Connections == nil || len(state.Connections) != 0 {
		t.Fatalf("initial state: %+v", state)
	}
	h.call(http.MethodPut, "/api/gitlab", map[string]string{"instance": instance + "/", "name": "Work", "token": "first-token"}, http.StatusOK, &state)
	if !state.Linked || len(state.Connections) != 1 || state.Connections[0].Instance != instance || state.Connections[0].AccountID != 42 {
		t.Fatalf("saved state: %+v", state)
	}
	first := state.Connections[0]
	path := fmt.Sprintf("/api/gitlab/%d", first.ID)
	h.call(http.MethodPut, "/api/gitlab", map[string]string{"instance": instance, "name": "Org", "token": "second-token"}, http.StatusOK, &state)
	if len(state.Connections) != 2 || state.Connections[1].ID <= first.ID {
		t.Fatalf("multiple accounts: %+v", state)
	}
	h.call(http.MethodPut, "/api/gitlab", map[string]string{"instance": instance, "token": "first-token"}, http.StatusConflict, nil)
	h.call(http.MethodPut, path, map[string]string{"token": "other-account-token"}, http.StatusConflict, nil)
	h.call(http.MethodPut, path, map[string]string{"name": "ignored", "token": "replacement-token"}, http.StatusOK, &state)
	if state.Connections[0].ID != first.ID || state.Connections[0].Name != first.Name || state.Connections[0].Login != "renamed-user" || state.Connections[0].Revision != first.Revision+1 || state.Connections[0].LinkedAt != first.LinkedAt {
		t.Fatalf("replacement: %+v", state)
	}
	h.call(http.MethodPatch, path, map[string]string{"name": "Renamed"}, http.StatusOK, &state)
	if state.Connections[0].Name != "Renamed" {
		t.Fatalf("rename: %+v", state)
	}
	var user struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	h.call(http.MethodPost, path+"/check", nil, http.StatusOK, &user)
	if user.ID != 42 || user.Username != "renamed-user" {
		t.Fatalf("check: %+v", user)
	}
	response := h.raw(http.MethodGet, "/api/gitlab", nil)
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("read metadata: %v", err)
	}
	if strings.Contains(string(body), "replacement-token") || strings.Contains(string(body), `"token"`) {
		t.Fatal("token exposed by metadata")
	}
	h.call(http.MethodDelete, path, nil, http.StatusNoContent, nil)
	h.call(http.MethodGet, "/api/gitlab", nil, http.StatusOK, &state)
	if !state.Linked || len(state.Connections) != 1 || state.Connections[0].ID == first.ID {
		t.Fatalf("delete affected another account: %+v", state)
	}
	h.call(http.MethodPost, path+"/check", nil, http.StatusNotFound, nil)
	h.call(http.MethodDelete, path, nil, http.StatusNotFound, nil)
}

func TestGitlabReplacementCannotSendTokenToAnotherInstance(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(other.Close)
	h := newHub(t, "")
	h.api.Client = other.Client()
	link, err := h.store.SaveGitlab(t.Context(), 0, "https://gitlab.com", "existing-token", 42, "operator", "Work")
	if err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPut, fmt.Sprintf("/api/gitlab/%d", link.ID), map[string]string{"instance": other.URL, "token": "replacement-token"}, http.StatusConflict, nil)
	h.call(http.MethodPut, "/api/gitlab/999", map[string]string{"instance": other.URL, "token": "replacement-token"}, http.StatusNotFound, nil)
	if calls.Load() != 0 {
		t.Fatal("replacement sent token before validating saved instance/connection")
	}
	credential, err := h.store.GitlabCredential(t.Context(), link.ID)
	if err != nil || credential.Token != "existing-token" || credential.Revision != 1 {
		t.Fatalf("failed replacement modified connection: %v", err)
	}
}

func TestGitlabCallerValidationAndAuthentication(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	for _, id := range []string{"0", "-1", "not-a-number"} {
		for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
			h.call(method, "/api/gitlab/"+id, map[string]string{"name": "Work", "token": "unused"}, http.StatusBadRequest, nil)
		}
		h.call(http.MethodPost, "/api/gitlab/"+id+"/check", nil, http.StatusBadRequest, nil)
	}
	h.call(http.MethodPut, "/api/gitlab", map[string]string{"token": " "}, http.StatusBadRequest, nil)
	for _, instance := range []string{"http://gitlab.example", "https://user:password@gitlab.example", "https://gitlab.example?token=secret"} {
		h.call(http.MethodPut, "/api/gitlab", map[string]string{"instance": instance, "token": "unused"}, http.StatusBadRequest, nil)
	}
	h.call(http.MethodPatch, "/api/gitlab/999", map[string]string{"name": " "}, http.StatusBadRequest, nil)
	h.call(http.MethodPatch, "/api/gitlab/999", map[string]string{"name": "Work"}, http.StatusNotFound, nil)
	h.token = ""
	for _, path := range []string{"/api/gitlab", "/api/gitlab/1", "/api/gitlab/1/check"} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodPost} {
			// The real auth middleware protects even unsupported verbs under the operator API.
			h.call(method, path, nil, http.StatusUnauthorized, nil)
		}
	}
}

func TestGitlabRefusalDoesNotSaveOrExposeTokens(t *testing.T) {
	t.Parallel()
	const secret = "glpat-private-account-token"
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, secret)
	}))
	t.Cleanup(upstream.Close)
	h := newHub(t, "")
	h.api.Client = upstream.Client()
	response := h.raw(http.MethodPut, "/api/gitlab", map[string]string{"instance": upstream.URL, "token": secret})
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusBadGateway {
		t.Fatalf("refusal status: %d, %v", response.StatusCode, err)
	}
	if strings.Contains(string(body), secret) || strings.Contains(h.said.String(), secret) {
		t.Fatal("upstream failure exposed token")
	}
	links, err := h.store.GitlabLinks(t.Context())
	if err != nil || len(links) != 0 {
		t.Fatalf("refused token persisted: %v", err)
	}
}

func TestGitlabCheckRejectsChangedAccount(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":43,"username":"other"}`)
	}))
	t.Cleanup(upstream.Close)
	h := newHub(t, "")
	h.api.Client = upstream.Client()
	link, err := h.store.SaveGitlab(t.Context(), 0, upstream.URL, "token", 42, "operator", "Work")
	if err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPost, fmt.Sprintf("/api/gitlab/%d/check", link.ID), nil, http.StatusConflict, nil)
	credential, err := h.store.GitlabCredential(t.Context(), link.ID)
	if err != nil || credential.AccountID != 42 {
		t.Fatalf("check changed stored identity: %v", err)
	}
	var github api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &github)
	if github.Linked {
		t.Fatal("GitLab connection changed GitHub linked state")
	}
	if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, "github-token", "operator", "GitHub"); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodDelete, fmt.Sprintf("/api/gitlab/%d", link.ID), nil, http.StatusNoContent, nil)
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &github)
	if !github.Linked || len(github.Connections) != 1 {
		t.Fatal("removing GitLab changed GitHub connections")
	}
}
