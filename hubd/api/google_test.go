package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

type googleAPITransport struct {
	endpoint *url.URL
	base     http.RoundTripper
}

func (g googleAPITransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.URL.Scheme, copy.URL.Host = g.endpoint.Scheme, g.endpoint.Host
	return g.base.RoundTrip(copy)
}

type googleBoundary struct {
	exchanges           atomic.Int32
	refreshes           atomic.Int32
	identities          atomic.Int32
	impersonations      atomic.Int32
	lastRefresh         atomic.Value
	refreshDenied       atomic.Bool
	impersonationDenied atomic.Bool
	omitCodeRefresh     bool
	omitRefreshRotation bool
	subject             string
	mu                  sync.Mutex
	attempts            map[string]*googleExchange
}

type googleExchange struct {
	challenge string
	redirect  string
	clientID  string
	entered   chan struct{}
	block     <-chan struct{}
	denied    bool
}

func withGoogle(t *testing.T, h *hub, boundary *googleBoundary) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
				return
			}
			grant := struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token,omitempty"`
				ExpiresIn    int64  `json:"expires_in"`
				TokenType    string `json:"token_type"`
			}{AccessToken: "operator-access-fixture", RefreshToken: "refresh-fixture", ExpiresIn: 3600, TokenType: "Bearer"}
			if r.PostForm.Get("grant_type") == "refresh_token" {
				boundary.refreshes.Add(1)
				boundary.lastRefresh.Store(r.PostForm.Get("refresh_token"))
				if boundary.omitRefreshRotation {
					grant.RefreshToken = ""
				}
			}
			if r.PostForm.Get("grant_type") == "refresh_token" && boundary.refreshDenied.Load() {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"private provider detail"}`))
				return
			}
			if r.PostForm.Get("grant_type") == "authorization_code" {
				boundary.exchanges.Add(1)
				if boundary.omitCodeRefresh {
					grant.RefreshToken = ""
				}
				challenge := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
				boundary.mu.Lock()
				expected, ok := boundary.attempts[r.PostForm.Get("code")]
				var exchange googleExchange
				if ok {
					exchange = *expected
				}
				boundary.mu.Unlock()
				if !ok || base64.RawURLEncoding.EncodeToString(challenge[:]) != exchange.challenge || r.PostForm.Get("redirect_uri") != exchange.redirect || r.PostForm.Get("client_id") != exchange.clientID || r.PostForm.Get("client_secret") != "client-secret-fixture" {
					t.Error("code exchange did not use its own PKCE, callback and client authentication")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				close(exchange.entered)
				if exchange.block != nil {
					select {
					case <-exchange.block:
					case <-r.Context().Done():
						return
					}
				}
				if exchange.denied {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					return
				}
			}
			_ = json.NewEncoder(w).Encode(grant)
		case "/v1/userinfo":
			boundary.identities.Add(1)
			if r.Header.Get("Authorization") != "Bearer operator-access-fixture" {
				t.Error("identity request missing operator authorization")
			}
			subject := "human-subject"
			if boundary.subject != "" {
				subject = boundary.subject
			}
			_ = json.NewEncoder(w).Encode(gcp.Identity{Subject: subject, Email: "operator@example.test", EmailVerified: true})
		default:
			if !strings.HasSuffix(r.URL.Path, ":generateAccessToken") {
				t.Errorf("unexpected Google path %s", r.URL.Path)
			}
			boundary.impersonations.Add(1)
			if boundary.impersonationDenied.Load() {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"message":"private provider detail","status":"PERMISSION_DENIED"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(gcp.Token{AccessToken: "derived-fixture", ExpiresAt: time.Now().Add(gcp.RuntimeLifetime)})
		}
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	h.api.GoogleHTTP = &http.Client{Transport: googleAPITransport{endpoint: endpoint, base: server.Client().Transport}}
}

func beginGoogle(t *testing.T, h *hub, boundary *googleBoundary) api.GoogleAuthorization {
	t.Helper()
	h.call(http.MethodPut, "/api/google/client", map[string]string{"clientId": "client-fixture", "clientSecret": "client-secret-fixture"}, http.StatusOK, nil)
	return startGoogleAuthorization(t, h, boundary)
}

func startGoogleAuthorization(t *testing.T, h *hub, boundary *googleBoundary) api.GoogleAuthorization {
	t.Helper()
	var start api.GoogleAuthorization
	h.call(http.MethodPost, "/api/google/authorize", map[string]string{"redirectUri": "http://127.0.0.1:43917/oauth/google/callback"}, http.StatusOK, &start)
	recordGoogleAuthorization(t, boundary, start)
	return start
}

func recordGoogleAuthorization(t *testing.T, boundary *googleBoundary, start api.GoogleAuthorization) {
	t.Helper()
	parsed, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	challenge := parsed.Query().Get("code_challenge")
	if parsed.Host != "accounts.google.com" || parsed.Query().Get("code_challenge_method") != "S256" || challenge == "" || parsed.Query().Get("client_secret") != "" || parsed.Query().Get("state") != start.State {
		t.Fatal("authorization URL did not preserve the public PKCE/state contract")
	}
	state, err := base64.RawURLEncoding.DecodeString(start.State)
	if err != nil || len(state) != 32 {
		t.Fatal("authorization state is not a 256-bit nonce")
	}
	boundary.mu.Lock()
	defer boundary.mu.Unlock()
	if boundary.attempts == nil {
		boundary.attempts = make(map[string]*googleExchange)
	}
	if _, exists := boundary.attempts[start.State]; exists {
		t.Fatal("authorization state was reused")
	}
	boundary.attempts[start.State] = &googleExchange{challenge: challenge, redirect: parsed.Query().Get("redirect_uri"), clientID: parsed.Query().Get("client_id"), entered: make(chan struct{})}
}

func holdGoogleExchange(t *testing.T, boundary *googleBoundary, state string) (<-chan struct{}, func()) {
	t.Helper()
	block := make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	t.Cleanup(release)
	boundary.mu.Lock()
	defer boundary.mu.Unlock()
	exchange, ok := boundary.attempts[state]
	if !ok {
		t.Fatal("attempt must be registered before holding its exchange")
	}
	exchange.block = block
	return exchange.entered, release
}

func TestGoogleAuthorizationPersistsWithoutReturningTokens(t *testing.T) {
	h := newHub(t, "")
	boundary := &googleBoundary{}
	withGoogle(t, h, boundary)
	start := beginGoogle(t, h, boundary)
	var status store.GoogleStatus
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": start.State, "code": start.State}, http.StatusOK, &status)
	if !status.Connected || status.Email != "operator@example.test" {
		t.Fatal("verified Google identity not connected")
	}
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": start.State, "code": "code-fixture"}, http.StatusConflict, nil)
	if boundary.exchanges.Load() != 1 {
		t.Fatal("replayed code reached Google")
	}
	var checked json.RawMessage
	h.call(http.MethodPost, "/api/google/check", map[string]string{"serviceAccount": "reader@test.iam.gserviceaccount.com"}, http.StatusOK, &checked)
	assertGoogleCheck(t, h, "reader@test.iam.gserviceaccount.com", "impersonation", "")
	assertGoogleOutputRedacted(t, string(checked))
	if boundary.refreshes.Load() != 1 || boundary.impersonations.Load() != 1 {
		t.Fatal("named check did not reach both Google boundaries")
	}
	if strings.Contains(string(checked), "derived-fixture") || strings.Contains(h.said.String(), "refresh-fixture") {
		t.Fatal("credential appeared in operator output")
	}
	boundary.refreshDenied.Store(true)
	h.call(http.MethodPost, "/api/google/check", map[string]string{}, http.StatusConflict, &checked)
	assertGoogleCheck(t, h, "", "refresh", "authorization_required")
	assertGoogleOutputRedacted(t, string(checked)+h.said.String())
	h.call(http.MethodGet, "/api/google", nil, http.StatusOK, &status)
	if status.Connected || !status.ReconnectRequired || status.Email != "operator@example.test" {
		t.Fatal("invalid grant was not exposed as reconnect-required")
	}
	status = store.GoogleStatus{}
	h.call(http.MethodDelete, "/api/google", nil, http.StatusOK, &status)
	if status.Connected || !status.Configured || status.LastCheck != nil {
		t.Fatal("disconnect did not retain only client settings")
	}
}

func assertGoogleOutputRedacted(t *testing.T, output string) {
	t.Helper()
	for _, private := range []string{"client-secret-fixture", "operator-access-fixture", "refresh-fixture", "rotated-fixture", "derived-fixture", "private provider detail", "invalid_grant", "PERMISSION_DENIED"} {
		if strings.Contains(output, private) {
			t.Fatalf("Google operator output contains %q", private)
		}
	}
}

func assertGoogleCheck(t *testing.T, h *hub, account, stage, failure string) {
	t.Helper()
	var body json.RawMessage
	h.call(http.MethodGet, "/api/google", nil, http.StatusOK, &body)
	assertGoogleOutputRedacted(t, string(body)+h.said.String())
	var status store.GoogleStatus
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatal(err)
	}
	if status.LastCheck == nil {
		t.Fatal("Google status omitted the persisted check")
	}
	check := *status.LastCheck
	if check.ServiceAccount != account || check.Stage != stage || check.Error != failure {
		t.Fatalf("persisted Google check = %+v", check)
	}
	if _, err := time.Parse(time.RFC3339Nano, check.CheckedAt); err != nil {
		t.Fatalf("check timestamp = %q: %v", check.CheckedAt, err)
	}
	stored, err := h.store.GoogleStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if stored.LastCheck == nil || *stored.LastCheck != check {
		t.Fatalf("status reread changed Google check: %+v", stored.LastCheck)
	}
}

func TestGoogleCheckPersistsRefreshSuccessAndNamedImpersonationFailure(t *testing.T) {
	h := newHub(t, "")
	boundary := &googleBoundary{}
	withGoogle(t, h, boundary)
	start := beginGoogle(t, h, boundary)
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": start.State, "code": start.State}, http.StatusOK, nil)
	var body json.RawMessage
	h.call(http.MethodPost, "/api/google/check", map[string]string{}, http.StatusOK, &body)
	assertGoogleCheck(t, h, "", "refresh", "")
	assertGoogleOutputRedacted(t, string(body))
	if boundary.refreshes.Load() != 1 || boundary.impersonations.Load() != 0 {
		t.Fatal("refresh-only check did not reach exactly the refresh boundary")
	}
	boundary.impersonationDenied.Store(true)
	account := "denied@test.iam.gserviceaccount.com"
	h.call(http.MethodPost, "/api/google/check", map[string]string{"serviceAccount": account}, http.StatusConflict, &body)
	assertGoogleCheck(t, h, account, "impersonation", "permission_denied")
	assertGoogleOutputRedacted(t, string(body))
	if boundary.refreshes.Load() != 2 || boundary.impersonations.Load() != 1 {
		t.Fatal("named check did not refresh before attempting impersonation")
	}
	boundary.refreshDenied.Store(true)
	h.call(http.MethodPost, "/api/google/check", map[string]string{"serviceAccount": account}, http.StatusConflict, &body)
	assertGoogleCheck(t, h, account, "refresh", "authorization_required")
	assertGoogleOutputRedacted(t, string(body))
	if boundary.refreshes.Load() != 3 || boundary.impersonations.Load() != 1 {
		t.Fatal("failed refresh reached impersonation")
	}
	h.call(http.MethodPut, "/api/google/client", map[string]string{"clientId": "replacement-client", "clientSecret": "replacement-secret"}, http.StatusOK, nil)
	var status store.GoogleStatus
	h.call(http.MethodGet, "/api/google", nil, http.StatusOK, &status)
	if status.LastCheck != nil {
		t.Fatal("client replacement retained stale Google check evidence")
	}
}

func TestGoogleAccessOnlyAuthorizationRequiresVerifiedCurrentRefresh(t *testing.T) {
	for _, tc := range []struct {
		name          string
		connected     bool
		rotate        bool
		revoked       bool
		subject       string
		wantStatus    int
		wantRefreshes int32
	}{
		{name: "first connection", wantStatus: http.StatusConflict},
		{name: "same human reconnect", connected: true, wantStatus: http.StatusOK, wantRefreshes: 1},
		{name: "rotation during pending exchange", connected: true, rotate: true, wantStatus: http.StatusOK, wantRefreshes: 1},
		{name: "revoked retained grant", connected: true, revoked: true, wantStatus: http.StatusConflict, wantRefreshes: 1},
		{name: "different human", connected: true, subject: "other-human", wantStatus: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHub(t, "")
			boundary := &googleBoundary{omitCodeRefresh: true, omitRefreshRotation: true, subject: tc.subject}
			boundary.refreshDenied.Store(tc.revoked)
			withGoogle(t, h, boundary)
			h.call(http.MethodPut, "/api/google/client", map[string]string{"clientId": "client-fixture", "clientSecret": "client-secret-fixture"}, http.StatusOK, nil)
			before, err := h.store.GoogleStatus(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if tc.connected {
				before, err = h.store.AuthorizeGoogle(t.Context(), before.Revision, "human-subject", "operator@example.test", "refresh-fixture")
				if err != nil {
					t.Fatal(err)
				}
				if err := h.store.RequireGoogleReauthentication(t.Context(), before.Revision); err != nil {
					t.Fatal(err)
				}
			}
			start := startGoogleAuthorization(t, h, boundary)
			wantRefresh := "refresh-fixture"
			rotated := make(chan error, 1)
			if tc.rotate {
				wantRefresh = "rotated-fixture"
				entered, release := holdGoogleExchange(t, boundary, start.State)
				go func() {
					defer release()
					select {
					case <-entered:
						rotated <- h.store.RefreshGoogle(t.Context(), before.Revision, "rotated-fixture")
					case <-t.Context().Done():
						rotated <- t.Context().Err()
					}
				}()
			}
			var body json.RawMessage
			h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": start.State, "code": start.State}, tc.wantStatus, &body)
			if tc.rotate {
				if err := <-rotated; err != nil {
					t.Fatal(err)
				}
			}
			assertGoogleOutputRedacted(t, string(body)+h.said.String())
			if boundary.exchanges.Load() != 1 || boundary.identities.Load() != 1 || boundary.refreshes.Load() != tc.wantRefreshes {
				t.Fatalf("boundary calls: exchange=%d identity=%d refresh=%d", boundary.exchanges.Load(), boundary.identities.Load(), boundary.refreshes.Load())
			}
			if tc.wantRefreshes != 0 && boundary.lastRefresh.Load() != wantRefresh {
				t.Fatal("completion did not verify the current stored refresh token at Google")
			}
			credentials, err := h.store.GoogleCredentials(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantStatus == http.StatusOK {
				var status store.GoogleStatus
				if err := json.Unmarshal(body, &status); err != nil {
					t.Fatal(err)
				}
				if !status.Connected || status.ReconnectRequired || !credentials.Connected || credentials.RefreshToken != wantRefresh || credentials.Subject != "human-subject" {
					t.Fatal("same-human reconnect did not retain the verified current offline grant")
				}
			} else if credentials.Connected || credentials.Revision != before.Revision {
				t.Fatal("rejected access-only authorization committed a connected success")
			}
		})
	}
}

func TestGoogleRejectsWrongExpiredAndCrossSessionAttempts(t *testing.T) {
	h := newHub(t, "")
	boundary := &googleBoundary{}
	withGoogle(t, h, boundary)
	start := beginGoogle(t, h, boundary)
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": "wrong", "code": "code"}, http.StatusConflict, nil)
	original := h.token
	other, err := h.store.CreateOperatorSession(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h.token = other
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": start.State, "code": "code"}, http.StatusConflict, nil)
	h.token = original
	h.clock(time.Now().Add(10 * time.Minute))
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": start.State, "code": "code"}, http.StatusConflict, nil)
	if boundary.exchanges.Load() != 0 {
		t.Fatal("invalid attempt reached Google")
	}
}

type googleHTTPResult struct {
	status int
	body   []byte
	err    error
}

func sendGoogleHTTP(t *testing.T, h *hub, path string, asked map[string]string) <-chan googleHTTPResult {
	t.Helper()
	body, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.url+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", appOrigin)
	finished := make(chan googleHTTPResult, 1)
	go func() {
		response, err := h.client.Do(req)
		if err != nil {
			finished <- googleHTTPResult{err: err}
			return
		}
		body, readErr := io.ReadAll(response.Body)
		finished <- googleHTTPResult{status: response.StatusCode, body: body, err: errors.Join(readErr, response.Body.Close())}
	}()
	return finished
}

func finishGoogleHTTP(t *testing.T, finished <-chan googleHTTPResult, want int) []byte {
	t.Helper()
	select {
	case result := <-finished:
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.status != want {
			t.Fatalf("Google HTTP status = %d, want %d: %s", result.status, want, result.body)
		}
		return result.body
	case <-t.Context().Done():
		t.Fatal("Google HTTP request never finished")
	}
	return nil
}

func TestGoogleOutOfOrderStartsKeepIndependentAttempts(t *testing.T) {
	for _, winner := range []string{"earlier arrival", "later arrival"} {
		t.Run(winner, func(t *testing.T) {
			h := newHub(t, "")
			boundary := &googleBoundary{}
			withGoogle(t, h, boundary)
			h.call(http.MethodPut, "/api/google/client", map[string]string{"clientId": "client-fixture", "clientSecret": "client-secret-fixture"}, http.StatusOK, nil)
			// A was sent first but reaches the real handler only after B starts.
			entered, block := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(block) })
			handler := h.api.Handler()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-block:
					handler.ServeHTTP(w, r)
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(server.Close)
			t.Cleanup(release)
			delayed := *h
			delayed.url = server.URL
			aRequest := sendGoogleHTTP(t, &delayed, "/api/google/authorize", map[string]string{"redirectUri": "https://app.example/callback-a"})
			<-entered
			b := startGoogleAuthorization(t, h, boundary)
			release()
			var a api.GoogleAuthorization
			if err := json.Unmarshal(finishGoogleHTTP(t, aRequest, http.StatusOK), &a); err != nil {
				t.Fatal(err)
			}
			recordGoogleAuthorization(t, boundary, a)
			first, abandoned := b, a
			if winner == "later arrival" {
				first, abandoned = a, b
			}
			h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": first.State, "code": first.State}, http.StatusOK, nil)
			h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": abandoned.State, "code": abandoned.State}, http.StatusConflict, nil)
			if boundary.exchanges.Load() != 1 {
				t.Fatal("source change did not clear the other pending attempt")
			}
		})
	}
}

func TestGoogleFailedAttemptDoesNotConsumeAnother(t *testing.T) {
	h := newHub(t, "")
	boundary := &googleBoundary{}
	withGoogle(t, h, boundary)
	a := beginGoogle(t, h, boundary)
	b := startGoogleAuthorization(t, h, boundary)
	boundary.mu.Lock()
	boundary.attempts[a.State].denied = true
	boundary.mu.Unlock()
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": a.State, "code": a.State}, http.StatusConflict, nil)
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": a.State, "code": a.State}, http.StatusConflict, nil)
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": b.State, "code": b.State}, http.StatusOK, nil)
	if boundary.exchanges.Load() != 2 {
		t.Fatal("failed attempt was replayed or consumed another attempt")
	}
}

func TestGoogleConcurrentCompletionsUseDurableSourceRevision(t *testing.T) {
	h := newHub(t, "")
	boundary := &googleBoundary{}
	withGoogle(t, h, boundary)
	a := beginGoogle(t, h, boundary)
	entered, release := holdGoogleExchange(t, boundary, a.State)
	aRequest := sendGoogleHTTP(t, h, "/api/google/complete", map[string]string{"state": a.State, "code": a.State})
	<-entered
	// A is consumed and exchanging. Neither a replay nor B's start may replace it.
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": a.State, "code": a.State}, http.StatusConflict, nil)
	b := startGoogleAuthorization(t, h, boundary)
	var winner store.GoogleStatus
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": b.State, "code": b.State}, http.StatusOK, &winner)
	release()
	finishGoogleHTTP(t, aRequest, http.StatusConflict)
	var final store.GoogleStatus
	h.call(http.MethodGet, "/api/google", nil, http.StatusOK, &final)
	if !final.Connected || final.Revision != winner.Revision || boundary.exchanges.Load() != 2 {
		t.Fatal("late completion changed the winning durable source")
	}
}

func TestGoogleInvalidationFencesConsumedAndPendingAttempts(t *testing.T) {
	for _, change := range []string{"disconnect", "configure", "durable source replacement", "expiry"} {
		t.Run(change, func(t *testing.T) {
			h := newHub(t, "")
			boundary := &googleBoundary{}
			withGoogle(t, h, boundary)
			a := beginGoogle(t, h, boundary)
			b := startGoogleAuthorization(t, h, boundary)
			entered, release := holdGoogleExchange(t, boundary, a.State)
			aRequest := sendGoogleHTTP(t, h, "/api/google/complete", map[string]string{"state": a.State, "code": a.State})
			<-entered
			var changed store.GoogleStatus
			switch change {
			case "disconnect":
				h.call(http.MethodDelete, "/api/google", nil, http.StatusOK, &changed)
			case "configure":
				h.call(http.MethodPut, "/api/google/client", map[string]string{"clientId": "replacement-client", "clientSecret": "client-secret-fixture"}, http.StatusOK, &changed)
			case "durable source replacement":
				previous, err := h.store.GoogleStatus(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				changed, err = h.store.AuthorizeGoogle(t.Context(), previous.Revision, "replacement-subject", "replacement@example.test", "replacement-refresh")
				if err != nil {
					t.Fatal(err)
				}
				// A start notices durable changes even if they bypassed this API instance.
				startGoogleAuthorization(t, h, boundary)
			case "expiry":
				h.clock(time.Now().Add(6 * time.Minute))
				h.call(http.MethodGet, "/api/google", nil, http.StatusOK, &changed)
			}
			h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": b.State, "code": b.State}, http.StatusConflict, nil)
			release()
			finishGoogleHTTP(t, aRequest, http.StatusConflict)
			var final store.GoogleStatus
			h.call(http.MethodGet, "/api/google", nil, http.StatusOK, &final)
			if final.Revision != changed.Revision || final.Subject != changed.Subject || final.Connected != changed.Connected || boundary.exchanges.Load() != 1 {
				t.Fatal("late authorization changed the replacement source or uncleared attempt reached Google")
			}
		})
	}
}

func TestGooglePendingCapacityDoesNotEvictAndExpiredAttemptsArePurged(t *testing.T) {
	h := newHub(t, "")
	boundary := &googleBoundary{}
	withGoogle(t, h, boundary)
	first := beginGoogle(t, h, boundary)
	// The documented hub-wide authenticated-caller limit is 32 unconsumed attempts.
	const pendingLimit = 32
	for range pendingLimit - 1 {
		startGoogleAuthorization(t, h, boundary)
	}
	h.call(http.MethodPost, "/api/google/authorize", map[string]string{"redirectUri": "https://app.example/callback"}, http.StatusTooManyRequests, nil)
	// Another authenticated session cannot consume an existing owner's slot.
	original := h.token
	other, err := h.store.CreateOperatorSession(t.Context(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h.token = other
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": first.State, "code": first.State}, http.StatusConflict, nil)
	h.call(http.MethodPost, "/api/google/authorize", map[string]string{"redirectUri": "https://app.example/callback"}, http.StatusTooManyRequests, nil)
	h.token = original
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": first.State, "code": first.State}, http.StatusOK, nil)
	var expired api.GoogleAuthorization
	for range pendingLimit {
		expired = startGoogleAuthorization(t, h, boundary)
	}
	h.clock(time.Now().Add(6 * time.Minute))
	fresh := startGoogleAuthorization(t, h, boundary)
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": expired.State, "code": expired.State}, http.StatusConflict, nil)
	h.call(http.MethodPost, "/api/google/complete", map[string]string{"state": fresh.State, "code": fresh.State}, http.StatusOK, nil)
	if boundary.exchanges.Load() != 2 {
		t.Fatal("expiry or owner rejection reached the Google provider")
	}
}
