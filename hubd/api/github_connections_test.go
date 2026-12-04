package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestGithubNamedConnectionLifecycle(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login := "operator"
		if r.Header.Get("Authorization") == "Bearer other" {
			login = "other"
		}
		write(t, w, struct {
			Login string `json:"login"`
		}{login})
	}))
	t.Cleanup(server.Close)
	h := newHub(t, server.URL)
	var state api.GithubState
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "first", "name": "Work"}, http.StatusOK, &state)
	first := state.Connections[0]
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "second", "name": "Personal"}, http.StatusOK, &state)
	if len(state.Connections) != 2 || state.Connections[0].Name != "Work" {
		t.Fatalf("state: %+v", state)
	}
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "first"}, http.StatusConflict, nil)
	path := fmt.Sprintf("/api/github/%d", first.ID)
	h.call(http.MethodPut, path, map[string]string{"token": "other"}, http.StatusConflict, nil)
	h.call(http.MethodPut, path, map[string]string{"token": "replacement"}, http.StatusOK, &state)
	if state.Connections[0].ID != first.ID || state.Connections[0].Name != first.Name || state.Connections[0].Revision <= first.Revision {
		t.Fatalf("replacement: %+v", state)
	}
	h.call(http.MethodPatch, path, map[string]string{"name": "Renamed"}, http.StatusOK, &state)
	if state.Connections[0].Name != "Renamed" {
		t.Fatalf("rename: %+v", state)
	}
	h.call(http.MethodPatch, path, map[string]string{"name": "  "}, http.StatusBadRequest, nil)
	var check struct {
		Login string `json:"login"`
	}
	h.call(http.MethodPost, path+"/check", nil, http.StatusOK, &check)
	if check.Login != "operator" {
		t.Fatalf("check: %+v", check)
	}
	h.call(http.MethodDelete, path, nil, http.StatusNoContent, nil)
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)
	if !state.Linked || len(state.Connections) != 1 {
		t.Fatalf("delete removed other connection: %+v", state)
	}
	h.call(http.MethodDelete, path, nil, http.StatusNotFound, nil)
	h.call(http.MethodDelete, "/api/github", nil, http.StatusNotFound, nil)
}

func TestGithubCatalogUnionDiscardsFailedPagination(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.URL.Path == "/user" {
			write(t, w, struct {
				Login string `json:"login"`
			}{token})
			return
		}
		type repo struct {
			ID     int64  `json:"id"`
			Name   string `json:"full_name"`
			Pushed string `json:"pushed_at"`
		}
		switch token {
		case "broken":
			if r.URL.Query().Get("page") == "2" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			page := []repo{}
			for i := range 100 {
				page = append(page, repo{int64(i + 100), fmt.Sprintf("discard/%d", i), ""})
			}
			write(t, w, page)
		case "first":
			write(t, w, []repo{{1, "owner/a", "2026-01-01T00:00:00Z"}, {2, "owner/b", "2026-02-01T00:00:00Z"}})
		case "second":
			write(t, w, []repo{{1, "owner/a", "2026-01-01T00:00:00Z"}, {3, "owner/c", "2026-02-01T00:00:00Z"}})
		default:
			write(t, w, []repo{})
		}
	}))
	t.Cleanup(server.Close)
	h := newHub(t, server.URL)
	for _, token := range []string{"broken", "first", "second", "empty"} {
		h.call(http.MethodPut, "/api/github", map[string]string{"token": token}, http.StatusOK, nil)
	}
	var catalog api.Catalog
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, &catalog)
	ids := []int64{}
	for _, repository := range catalog.Repositories {
		ids = append(ids, *repository.UpstreamID)
	}
	if !reflect.DeepEqual(ids, []int64{2, 3, 1}) || catalog.State != "partial" || len(catalog.Errors) != 1 || catalog.Errors[0].ConnectionID != 1 {
		t.Fatalf("catalog: %+v", catalog)
	}
}

func TestGithubOAuthUpsertPreservesNameAndTargetAccount(t *testing.T) {
	t.Parallel()
	stub := newDeviceGithub(t, "oauth", map[string]any{"access_token": "oauth"}, map[string]any{"access_token": "oauth"})
	h, base := newDeviceHub(t, stub)
	link, err := h.store.SaveGithub(t.Context(), 0, store.GithubOAuth, "old", "an-operator", "Work")
	if err != nil {
		t.Fatal(err)
	}
	start(t, h)
	answer := poll(t, h, base.Add(6*time.Second))
	if answer.Github == nil || len(answer.Github.Connections) != 1 || answer.Github.Connections[0].ID != link.ID || answer.Github.Connections[0].Name != "Work" {
		t.Fatalf("upsert: %+v", answer)
	}
	h.call(http.MethodPost, "/api/github/device", map[string]int64{"id": link.ID}, http.StatusOK, nil)
	answer = poll(t, h, base.Add(12*time.Second))
	if answer.Github == nil || answer.Github.Connections[0].Revision != link.Revision+2 {
		t.Fatalf("targeted: %+v", answer)
	}
}

func TestGithubCancelledCompletionCannotResurrectConnection(t *testing.T) {
	for _, deletion := range []bool{false, true} {
		t.Run(fmt.Sprint(deletion), func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login/device/code":
					_, _ = fmt.Fprint(w, `{"device_code":"secret","user_code":"code","verification_uri":"https://github.com/login/device","interval":5,"expires_in":900}`)
				case "/login/oauth/access_token":
					close(entered)
					<-release
					_, _ = fmt.Fprint(w, `{"access_token":"oauth"}`)
				case "/user":
					_, _ = fmt.Fprint(w, `{"login":"operator"}`)
				}
			}))
			t.Cleanup(server.Close)
			h := newHubWith(t, server.URL, server.URL, theClientID)
			base := time.Now()
			h.clock(base)
			link, err := h.store.SaveGithub(t.Context(), 0, store.GithubOAuth, "old", "operator", "Work")
			if err != nil {
				t.Fatal(err)
			}
			h.call(http.MethodPost, "/api/github/device", map[string]int64{"id": link.ID}, http.StatusOK, nil)
			h.clock(base.Add(6 * time.Second))
			done := make(chan *http.Response, 1)
			go func() { done <- h.raw(http.MethodPost, "/api/github/device/poll", nil) }()
			<-entered
			path := "/api/github/device"
			if deletion {
				path = fmt.Sprintf("/api/github/%d", link.ID)
			}
			h.call(http.MethodDelete, path, nil, http.StatusNoContent, nil)
			close(release)
			response := <-done
			_ = response.Body.Close()
			if response.StatusCode != http.StatusConflict {
				t.Fatalf("late poll status %d", response.StatusCode)
			}
			links, err := h.store.GithubLinks(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if deletion && len(links) != 0 {
				t.Fatalf("resurrected: %+v", links)
			}
			if !deletion && (len(links) != 1 || links[0].Revision != link.Revision) {
				t.Fatalf("cancelled replacement saved: %+v", links)
			}
		})
	}
}

func TestGithubMoveLookupFallsBackWithoutDisablingOtherRepositories(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/repos":
			_, _ = fmt.Fprint(w, `[]`)
		case "/repos/" + movedFrom:
			if r.Header.Get("Authorization") == "Bearer first" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%d,"full_name":%q}`, movedID, movedTo)
		case "/repos/owner/other":
			if r.Header.Get("Authorization") != "Bearer first" {
				t.Error("earlier repository denial disabled the first connection")
			}
			_, _ = fmt.Fprint(w, `{"id":123,"full_name":"owner/other"}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	h := newHub(t, server.URL)
	for _, token := range []string{"first", "second"} {
		if _, err := h.store.SaveGithub(t.Context(), 0, store.GithubPAT, token, token, ""); err != nil {
			t.Fatal(err)
		}
	}
	node := h.enroll("lookup")
	movedTopic(h, "tpc_move", node.ID, movedFrom)
	movedTopic(h, "tpc_other", node.ID, "owner/other")
	h.call(http.MethodGet, "/api/repositories", nil, http.StatusOK, nil)
	moves := projectMoves(h)
	if len(moves) != 1 || moves[0].From != movedFrom || moves[0].To != movedTo {
		t.Fatalf("moves: %+v", moves)
	}
}
