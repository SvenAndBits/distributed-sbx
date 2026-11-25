package gcp

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestCodeExchangeLeavesRefreshRetentionToVerifiedBroker(t *testing.T) {
	client := googleFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_ = json.NewEncoder(w).Encode(OAuthGrant{AccessToken: "access-only", ExpiresIn: 3600, TokenType: "Bearer"})
			return
		}
		_ = json.NewEncoder(w).Encode(Identity{Subject: "subject", Email: "unverified@example.test", EmailVerified: false})
	})
	grant, err := client.ExchangeCode(t.Context(), "client", "secret", "http://127.0.0.1/callback", "code", "verifier")
	if err != nil || grant.RefreshToken != "" || grant.AccessToken != "access-only" {
		t.Fatal("access-only response was not available for verified reconnect handling")
	}
	if _, err := client.Identity(t.Context(), "access"); err == nil {
		t.Fatal("unverified Google identity was accepted")
	}
}
