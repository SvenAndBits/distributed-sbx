package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalExchangeBindsInvocationAndIntrospection(t *testing.T) {
	var withdrawn atomic.Bool
	var issued atomic.Int32
	exchange := &Exchange{Audience: "urn:distributed:grant:fixture", Subject: "invocation-capability", Account: "reader@test.iam.gserviceaccount.com", Source: func(context.Context) (Token, error) {
		issued.Add(1)
		if withdrawn.Load() {
			return Token{}, errors.New("private-source-error")
		}
		return Token{AccessToken: "google-token-fixture", ExpiresAt: time.Now().Add(RuntimeLifetime)}, nil
	}}
	mux := http.NewServeMux()
	mux.Handle("/exchange", exchange)
	mux.HandleFunc("/introspect", exchange.Introspect)
	server := httptest.NewServer(mux)
	defer server.Close()
	post := func(path string, form url.Values, expected int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != expected || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("exchange status/cache = %d/%q", response.StatusCode, response.Header.Get("Cache-Control"))
		}
		return string(body)
	}
	form := url.Values{"grant_type": {ExchangeGrantType}, "subject_token_type": {AccessTokenType}, "requested_token_type": {AccessTokenType}, "audience": {exchange.Audience}, "subject_token": {"wrong"}}
	post("/exchange", form, http.StatusForbidden)
	form.Set("subject_token", exchange.Subject)
	form.Set("audience", "another-grant")
	post("/exchange", form, http.StatusForbidden)
	if issued.Load() != 0 {
		t.Fatal("wrong invocation reached the token source")
	}
	form.Set("audience", exchange.Audience)
	body := post("/exchange", form, http.StatusOK)
	if !strings.Contains(body, "google-token-fixture") || !strings.Contains(body, AccessTokenType) {
		t.Fatal("exchange did not return the requested token type")
	}
	var identity struct {
		Active   bool   `json:"active"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal([]byte(post("/introspect", url.Values{"token": {"google-token-fixture"}}, http.StatusOK)), &identity); err != nil {
		t.Fatal(err)
	}
	if !identity.Active || identity.Username != exchange.Account {
		t.Fatal("gcloud introspection identity was incorrect")
	}
	if body := post("/introspect", url.Values{"token": {"another-invocation-token"}}, http.StatusOK); strings.Contains(body, exchange.Account) || !strings.Contains(body, `"active":false`) {
		t.Fatal("introspection accepted an unissued token")
	}
	withdrawn.Store(true)
	if body := post("/exchange", form, http.StatusServiceUnavailable); strings.Contains(body, "private-source-error") || strings.Contains(body, "google-token-fixture") {
		t.Fatal("failed refresh leaked or reused credentials")
	}
}
