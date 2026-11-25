package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Only the Google boundary is redirected; requests still cross a real loopback socket.
type googleTransport struct {
	endpoint *url.URL
	base     http.RoundTripper
}

func (t googleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copy := req.Clone(req.Context())
	copy.URL.Scheme = t.endpoint.Scheme
	copy.URL.Host = t.endpoint.Host
	return t.base.RoundTrip(copy)
}

func googleFixture(t *testing.T, handler http.HandlerFunc) Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return Client{HTTP: &http.Client{Transport: googleTransport{endpoint: endpoint, base: server.Client().Transport}, Timeout: time.Second}}
}

func TestImpersonateExistingServiceAccountForms(t *testing.T) {
	for _, account := range []string{"reader@test-project.iam.gserviceaccount.com", "123-compute@developer.gserviceaccount.com", "test-project@appspot.gserviceaccount.com"} {
		t.Run(account, func(t *testing.T) {
			client := googleFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/-/serviceAccounts/"+account+":generateAccessToken" {
					t.Error("wrong impersonation target or method")
				}
				if r.Header.Get("Authorization") != "Bearer operator-fixture" {
					t.Error("operator authorization missing")
				}
				var body struct {
					Scope    []string `json:"scope"`
					Lifetime string   `json:"lifetime"`
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Lifetime != "900s" || len(body.Scope) != 1 || body.Scope[0] != CloudScope {
					t.Error("wrong impersonation scope or lifetime")
				}
				_ = json.NewEncoder(w).Encode(Token{AccessToken: "derived-fixture", ExpiresAt: time.Now().Add(RuntimeLifetime)})
			})
			token, err := client.Impersonate(t.Context(), "operator-fixture", account, RuntimeLifetime)
			if err != nil || token.AccessToken != "derived-fixture" {
				t.Fatalf("impersonation failed: %v", err)
			}
		})
	}
}

func TestImpersonateRejectsInvalidCallerWithoutUpstreamRequest(t *testing.T) {
	var calls atomic.Int32
	client := googleFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(Token{AccessToken: "valid-fixture", ExpiresAt: time.Now().Add(RuntimeLifetime)})
	})
	if _, err := client.Impersonate(t.Context(), "operator", "bad/reader@test.iam.gserviceaccount.com", RuntimeLifetime); err == nil {
		t.Fatal("accepted a path in an account")
	}
	if _, err := client.Impersonate(t.Context(), "operator", "reader@test.iam.gserviceaccount.com", 2*time.Hour); err == nil {
		t.Fatal("accepted an unsupported lifetime")
	}
	if calls.Load() != 0 {
		t.Fatal("invalid caller input reached Google")
	}
}

func TestImpersonateRejectsExpiredProviderToken(t *testing.T) {
	client := googleFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Token{AccessToken: "expired-fixture", ExpiresAt: time.Now().Add(-time.Minute)})
	})
	if _, err := client.Impersonate(t.Context(), "operator", "reader@test.iam.gserviceaccount.com", RuntimeLifetime); err == nil {
		t.Fatal("accepted an expired provider token")
	}
}

func TestRefreshKeepsOrReplacesRefreshCredential(t *testing.T) {
	for _, replacement := range []string{"", "replacement-fixture"} {
		t.Run("replacement="+replacement, func(t *testing.T) {
			client := googleFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "refresh-fixture" || r.Form.Get("client_secret") != "secret-fixture" {
					t.Error("incorrect refresh request")
				}
				_ = json.NewEncoder(w).Encode(OAuthGrant{AccessToken: "operator-fixture", RefreshToken: replacement, ExpiresIn: 3600, TokenType: "Bearer"})
			})
			grant, err := client.Refresh(t.Context(), "client", "secret-fixture", "refresh-fixture")
			if err != nil {
				t.Fatal(err)
			}
			want := "refresh-fixture"
			if replacement != "" {
				want = replacement
			}
			if grant.RefreshToken != want {
				t.Fatal("refresh credential was lost or not rotated")
			}
		})
	}
}

func TestProviderFailureNeverEchoesCredentials(t *testing.T) {
	client := googleFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"secret-fixture refresh-fixture"}`))
	})
	_, err := client.Refresh(t.Context(), "client", "secret-fixture", "refresh-fixture")
	var failure *APIError
	if !errors.As(err, &failure) || failure.Code != "authorization_required" || failure.Status != http.StatusBadRequest {
		t.Fatalf("expected authorization-required error, got %v", err)
	}
	if strings.Contains(err.Error(), "fixture") {
		t.Fatal("provider failure leaked credential material")
	}
}

func TestCredentialRequestHonorsCancellation(t *testing.T) {
	client := googleFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("cancelled call reached Google") })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := client.Impersonate(ctx, "operator", "reader@test.iam.gserviceaccount.com", RuntimeLifetime)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}
