package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestGithubOAuthCompletionValidatesFreshlyDuringKnownPause(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	var users, oauth atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			if users.Add(1) == 1 {
				w.Header().Set("Retry-After", "600")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			write(t, w, map[string]string{"login": "operator"})
		case "/login/device/code":
			oauth.Add(1)
			write(t, w, map[string]any{"device_code": "device", "user_code": "code", "verification_uri": "https://github.com/login/device", "interval": 5, "expires_in": 900})
		case "/login/oauth/access_token":
			oauth.Add(1)
			write(t, w, map[string]string{"access_token": "same-token"})
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)
	h := newHubWith(t, server.URL, server.URL, "client")
	h.api.Client = server.Client()
	h.when.Store(&now)
	link, err := h.store.SaveGithub(t.Context(), 0, store.GithubOAuth, "same-token", "operator", "Work")
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/github/%d/check", link.ID)
	h.call(http.MethodPost, path, nil, http.StatusBadGateway, nil)
	h.call(http.MethodPost, "/api/github/device", map[string]any{"id": link.ID}, http.StatusOK, nil)
	later := now.Add(5 * time.Second)
	h.when.Store(&later)
	var poll api.DevicePoll
	h.call(http.MethodPost, "/api/github/device/poll", nil, http.StatusOK, &poll)
	if poll.State != "linked" || users.Load() != 2 || oauth.Load() != 2 {
		t.Fatalf("OAuth did not validate freshly across retained pause: state=%s users=%d oauth=%d", poll.State, users.Load(), oauth.Load())
	}
	h.call(http.MethodPost, path, nil, http.StatusOK, nil)
	if users.Load() != 3 {
		t.Fatal("completion inherited prior revision's pause")
	}
}

func TestGithubNewTokenValidationIgnoresRetainedPauseAndKeepsNoFailure(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var reject atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/user" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		if reject.Load() {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		write(t, w, map[string]string{"login": "operator"})
	}))
	t.Cleanup(server.Close)
	h := newHub(t, server.URL)
	var state api.GithubState
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "same-token"}, http.StatusOK, &state)
	path := fmt.Sprintf("/api/github/%d", state.Connections[0].ID)
	reject.Store(true)
	h.call(http.MethodPost, path+"/check", nil, http.StatusBadGateway, nil)
	h.call(http.MethodPost, path+"/check", nil, http.StatusBadGateway, nil)
	if calls.Load() != 2 {
		t.Fatal("known Check did not retain pause")
	}
	for range 2 {
		h.call(http.MethodPut, path, map[string]string{"token": "same-token"}, http.StatusBadGateway, nil)
	}
	if calls.Load() != 4 {
		t.Fatal("newly supplied token was matched to a retained pause")
	}
	credentials, err := h.store.GithubCredentials(t.Context())
	if err != nil || len(credentials) != 1 || credentials[0].Revision != state.Connections[0].Revision {
		t.Fatal("failed validation changed the saved connection", err)
	}
	reject.Store(false)
	h.call(http.MethodPut, path, map[string]string{"token": "same-token"}, http.StatusOK, &state)
	h.call(http.MethodPost, path+"/check", nil, http.StatusOK, nil)
	if calls.Load() != 6 {
		t.Fatal("replacement retained an old or call-local pause")
	}
}
