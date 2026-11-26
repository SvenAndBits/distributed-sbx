package oauthgrant

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestOAuthValuesRedactSecretsWhenFormattedOrLogged(t *testing.T) {
	const secret = "fixture-secret"
	ok := true
	values := map[string]any{
		"grant":    Grant{Access: secret + "-access", Refresh: secret + "-refresh", Generation: 7},
		"request":  Request{Action: "commit", GrantID: "tpc/claude", Access: secret, Refresh: secret, Value: secret},
		"response": Response{OK: &ok, Access: secret, Refresh: secret, AccessSentinel: "sentinel-a", Minted: []MintedSecret{{Sentinel: "sentinel-m", Value: secret}}},
		"minted":   MintedSecret{Sentinel: "sentinel-m", Value: secret},
	}
	for name, value := range values {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			if text := fmt.Sprintf(format, value); strings.Contains(text, secret) {
				t.Errorf("%s formatted with %s exposed a secret", name, format)
			}
		}
		var logged strings.Builder
		slog.New(slog.NewTextHandler(&logged, nil)).Info("value", "value", value)
		if strings.Contains(logged.String(), secret) {
			t.Errorf("%s logged a secret", name)
		}
	}
	// Redaction keeps what a failure needs: which secrets are set, and the rest.
	if got := fmt.Sprint(Grant{Access: secret, Generation: 7}); got != "{Access:[redacted] Refresh: Generation:7}" {
		t.Errorf("grant = %s", got)
	}
	if got := fmt.Sprint(Response{AccessSentinel: "sentinel-a", Error: "grant_unavailable"}); !strings.Contains(got, "sentinel-a") || !strings.Contains(got, "grant_unavailable") {
		t.Errorf("response lost non-secret fields: %s", got)
	}
}
