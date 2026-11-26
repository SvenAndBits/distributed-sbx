package claudecredentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestClaudeDocumentPreservesUnrelatedFields(t *testing.T) {
	initial := []byte(`{"mcpOAuth":{"private":"mcp-secret"},"extra":[1,2],"claudeAiOauth":{"accessToken":"old-secret","refreshToken":"refresh-secret","carried":{"nested":true}}}`)
	next, err := patchOAuth(initial, map[string]json.RawMessage{"accessToken": json.RawMessage(`"new-secret"`)})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"claudeAiOauth":{"accessToken":"new-secret","carried":{"nested":true},"refreshToken":"refresh-secret"},"extra":[1,2],"mcpOAuth":{"private":"mcp-secret"}}`
	if string(next) != want {
		t.Fatal("OAuth update changed unrelated fields")
	}
	if !strings.Contains(string(initial), "old-secret") {
		t.Fatal("OAuth update mutated the original document")
	}
}

func TestClaudeDocumentRejectsMalformedWithoutSecrets(t *testing.T) {
	for _, data := range []string{"null", "[]", "secret", `{"claudeAiOauth":null}`, `{"claudeAiOauth":"secret"}`} {
		_, err := patchOAuth([]byte(data), nil)
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != Malformed || strings.Contains(err.Error(), "secret") {
			t.Fatalf("malformed document error = %v", err)
		}
	}
	_, err := patchOAuth([]byte(`{}`), map[string]json.RawMessage{"accessToken": json.RawMessage(`secret`)})
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != InvalidRequest || strings.Contains(err.Error(), "secret") {
		t.Fatalf("invalid patch error = %v", err)
	}
	if _, err := object([]byte(strings.Repeat(" ", maxDocumentBytes+1))); !errors.As(err, &failure) || failure.Kind != Malformed {
		t.Fatalf("oversized document error = %v", err)
	}
}

func TestClaudeItemRedactsAndCopiesPayload(t *testing.T) {
	item := Item{payload: []byte(`{"secret":"payload-secret"}`), reference: []byte("identity-secret"), keychain: "/private/secret.keychain-db", locked: true}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if strings.Contains(fmt.Sprintf(format, item), "secret") {
			t.Fatal("item formatter exposed credential data")
		}
	}
	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("item", "item", item)
	if strings.Contains(logged.String(), "secret") {
		t.Fatal("item log value exposed credential data")
	}
	copy := item.Payload()
	copy[0] = '!'
	if item.payload[0] != '{' {
		t.Fatal("Payload returned mutable native state")
	}
}
