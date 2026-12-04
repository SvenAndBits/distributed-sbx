package auth_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// The whole way in, over real HTTP against a real database.
//
// The web app is somewhere else — that is the point of the rewrite — so the hub
// under test is on one origin and every request in this file claims to come from
// another. A test that spoke to the hub from its own origin would be testing a
// hub nobody is going to run.

const (
	appOrigin = "http://localhost:5173"
	password  = "1234-5678-9abc-def0-1234-5678"
)

type hub struct {
	t      *testing.T
	store  *store.Store
	url    string
	client *http.Client
}

func newHub(t *testing.T) *hub {
	t.Helper()

	db := storetest.Open(t)

	hashed, err := auth.HashPassword(password)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if err := db.SetOperatorPassword(t.Context(), hashed); err != nil {
		t.Fatalf("set password: %v", err)
	}

	way, err := auth.New(db, auth.Config{Origins: []string{appOrigin}})
	if err != nil {
		t.Fatalf("build auth: %v", err)
	}

	server := httptest.NewServer(way.Config.CORS(way.Handler()))
	t.Cleanup(server.Close)

	return &hub{t: t, store: db, url: server.URL, client: server.Client()}
}

// call makes a request as the web app does: from another origin, with a token
// when it has one.
func (h *hub) call(method, path, token string, body any) (*http.Response, []byte) {
	h.t.Helper()

	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("encode body: %v", err)
		}
		payload = bytes.NewReader(encoded)
	}

	request, err := http.NewRequestWithContext(h.t.Context(), method, h.url+path, payload)
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Origin", appOrigin)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	h.t.Cleanup(func() { _ = response.Body.Close() })

	read, err := io.ReadAll(response.Body)
	if err != nil {
		h.t.Fatalf("read %s %s: %v", method, path, err)
	}

	return response, read
}

// logIn is a password login, and the token it hands back.
func (h *hub) logIn() string {
	h.t.Helper()

	response, body := h.call(http.MethodPost, "/api/auth/password", "",
		map[string]string{"password": password})
	if response.StatusCode != http.StatusOK {
		h.t.Fatalf("password login: status %d, body %s", response.StatusCode, body)
	}

	var session auth.Session
	if err := json.Unmarshal(body, &session); err != nil {
		h.t.Fatalf("decode session: %v", err)
	}
	if session.Token == "" {
		h.t.Fatal("a login handed back no token")
	}

	return session.Token
}

func (h *hub) state(token string) auth.State {
	h.t.Helper()

	response, body := h.call(http.MethodGet, "/api/auth/state", token, nil)
	if response.StatusCode != http.StatusOK {
		h.t.Fatalf("state: status %d, body %s", response.StatusCode, body)
	}

	var state auth.State
	if err := json.Unmarshal(body, &state); err != nil {
		h.t.Fatalf("decode state: %v", err)
	}

	return state
}

func TestThePasswordOpensASessionAndTheTokenCarriesIt(t *testing.T) {
	t.Parallel()

	hub := newHub(t)

	if hub.state("").Authenticated {
		t.Fatal("a caller with no token is authenticated")
	}

	token := hub.logIn()

	if !hub.state(token).Authenticated {
		t.Fatal("the token a login handed back does not stand for a login")
	}
	if hub.state("ses_nothing").Authenticated {
		t.Fatal("a token nobody issued stands for a login")
	}
}

func TestTheWrongPasswordSaysOnlyThat(t *testing.T) {
	t.Parallel()

	hub := newHub(t)

	response, body := hub.call(http.MethodPost, "/api/auth/password", "",
		map[string]string{"password": "not it"})
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.StatusCode)
	}

	// One message for a wrong password and for a hub with no operator: the
	// difference is not something a caller at this door gets to learn.
	var problem auth.Problem
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if problem.Error != "that is not the password" {
		t.Fatalf("error = %q, want the one message this door gives", problem.Error)
	}

	empty, _ := hub.call(http.MethodPost, "/api/auth/password", "", map[string]string{})
	if empty.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for a request that says nothing", empty.StatusCode)
	}
}

func TestLoggingOutEndsTheToken(t *testing.T) {
	t.Parallel()

	hub := newHub(t)
	token := hub.logIn()

	response, body := hub.call(http.MethodPost, "/api/auth/logout", token, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("logout: status %d, body %s", response.StatusCode, body)
	}

	if hub.state(token).Authenticated {
		t.Fatal("a token that was logged out still stands for a login")
	}
}

func TestAnOriginThisHubDoesNotAnswerIsRefused(t *testing.T) {
	t.Parallel()

	hub := newHub(t)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, hub.url+"/api/auth/state", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Origin", "https://not.this.hub")

	response, err := hub.client.Do(request)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.StatusCode)
	}
	// Even the refusal varies by origin, so a cache must not reuse it for an
	// origin that would have been allowed.
	if response.Header.Get("Vary") != "Origin" {
		t.Fatalf("vary = %q, want Origin", response.Header.Get("Vary"))
	}
	if response.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("a refused origin was told it is allowed")
	}
}

func TestTheConfiguredOriginIsAnswered(t *testing.T) {
	t.Parallel()

	hub := newHub(t)

	response, _ := hub.call(http.MethodGet, "/api/auth/state", "", nil)
	if got := response.Header.Get("Access-Control-Allow-Origin"); got != appOrigin {
		t.Fatalf("allow-origin = %q, want %q", got, appOrigin)
	}

	// And the preflight the browser sends before anything with a header on it.
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodOptions, hub.url+"/api/auth/logout", nil,
	)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Origin", appOrigin)
	request.Header.Set("Access-Control-Request-Method", "GET")
	request.Header.Set("Access-Control-Request-Headers", "authorization")

	preflight, err := hub.client.Do(request)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	defer func() { _ = preflight.Body.Close() }()

	if preflight.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", preflight.StatusCode)
	}
	if !bytes.Contains(
		[]byte(preflight.Header.Get("Access-Control-Allow-Headers")), []byte("Authorization"),
	) {
		t.Fatal("the preflight does not allow the header every call carries")
	}
}

func TestAConfigurationThatCouldNeverWorkIsRefused(t *testing.T) {
	t.Parallel()

	for _, config := range []auth.Config{
		{Origins: []string{"localhost:5173"}},
		{Origins: []string{"http://localhost:5173/app"}},
		{Origins: []string{"ftp://localhost"}},
	} {
		if err := config.Check(); err == nil {
			t.Fatalf("config %+v was accepted", config)
		}
	}

	// Hub and app on separate names is the arrangement this whole design is
	// for, and it is a configuration that has to be accepted.
	good := auth.Config{Origins: []string{"https://app.example.com"}}
	if err := good.Check(); err != nil {
		t.Fatalf("a hub and app on separate names was refused: %v", err)
	}
}

func TestALoginSetsACookieThatIsTheSession(t *testing.T) {
	t.Parallel()

	h := newHub(t)

	response, _ := h.call(http.MethodPost, "/api/auth/password", "",
		map[string]string{"password": password})

	var jar *http.Cookie
	for _, cookie := range response.Cookies() {
		if strings.HasPrefix(cookie.Name, "__Host-") {
			jar = cookie
		}
	}
	if jar == nil {
		t.Fatal("a login set no session cookie")
	}
	if !jar.HttpOnly {
		t.Error("the session cookie is readable by page script")
	}
	if !jar.Secure {
		t.Error("the session cookie is not Secure")
	}
	if jar.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", jar.SameSite)
	}
	if jar.Path != "/" {
		t.Errorf("Path = %q, want /", jar.Path)
	}

	// And it stands for the session on its own, with no Authorization header at
	// all — which is the whole point of it, and how a browser asks.
	if !h.stateWithCookie(jar).Authenticated {
		t.Fatal("the cookie alone did not stand for the login that set it")
	}
}

// Logging out takes the cookie back. One that outlived the session would be
// sent on the next request and refused, which reads as a broken hub rather
// than a finished login.
func TestLoggingOutClearsTheCookie(t *testing.T) {
	t.Parallel()

	h := newHub(t)

	response, _ := h.call(http.MethodPost, "/api/auth/password", "",
		map[string]string{"password": password})

	var jar *http.Cookie
	for _, cookie := range response.Cookies() {
		if strings.HasPrefix(cookie.Name, "__Host-") {
			jar = cookie
		}
	}
	if jar == nil {
		t.Fatal("a login set no session cookie")
	}

	out := h.raw(http.MethodPost, "/api/auth/logout", jar)
	defer func() { _ = out.Body.Close() }()

	cleared := false
	for _, cookie := range out.Cookies() {
		if strings.HasPrefix(cookie.Name, "__Host-") && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logging out left the session cookie in place")
	}

	// And the session behind it is closed, not merely forgotten by the browser:
	// a cookie somebody kept a copy of is worth nothing afterwards.
	if h.stateWithCookie(jar).Authenticated {
		t.Fatal("the cookie still stood for a session after logging out")
	}
}

// callWithCookie asks as a browser that has one, and reports only the status.
// stateWithCookie asks who the caller is carrying nothing but the cookie.
func (h *hub) stateWithCookie(jar *http.Cookie) auth.State {
	h.t.Helper()

	response := h.raw(http.MethodGet, "/api/auth/state", jar)
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		h.t.Fatalf("read state: %v", err)
	}

	var state auth.State
	if err := json.Unmarshal(body, &state); err != nil {
		h.t.Fatalf("decode state: %v", err)
	}

	return state
}

func (h *hub) raw(method, path string, jar *http.Cookie) *http.Response {
	h.t.Helper()

	request, err := http.NewRequestWithContext(h.t.Context(), method, h.url+path, nil)
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Origin", appOrigin)
	request.AddCookie(jar)

	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}

	return response
}
