package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestMCPResponseBoundsAndContent(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		contentType string
		body        string
		status      int
		want        string
	}{
		{name: "JSON", contentType: "application/json", body: `{"ok":true}`, status: 200},
		{name: "text", contentType: "text/plain; charset=utf-8", body: "conversation", status: 200},
		{name: "empty", status: 204},
		{name: "handler error", contentType: "application/json", body: `{"error":"no such topic"}`, status: 404, want: "no such topic"},
		{name: "binary", contentType: "application/octet-stream", body: "data", status: 200, want: "non-JSON, non-text"},
		{name: "stream", contentType: "text/event-stream", body: "data: 1\n\n", status: 200, want: "non-JSON, non-text"},
		{name: "invalid UTF-8", contentType: "text/plain", body: "\xff", status: 200, want: "non-JSON, non-text"},
		{name: "missing type", body: "content", status: 200, want: "non-JSON, non-text"},
		{name: "invalid JSON", contentType: "application/json", body: "{", status: 200, want: "invalid JSON"},
		{name: "binary failure", contentType: "application/octet-stream", body: "data", status: 500, want: "non-JSON, non-text"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := &mcpResponse{header: make(http.Header)}
			response.Header().Set("Content-Type", tt.contentType)
			response.WriteHeader(tt.status)
			if _, err := response.Write([]byte(tt.body)); err != nil {
				t.Fatal(err)
			}
			text, err := response.text()
			if tt.want == "" {
				if err != nil || text != tt.body {
					t.Fatalf("text = %q, error = %v", text, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
	response := &mcpResponse{header: make(http.Header)}
	response.Header().Set("Content-Type", "text/plain")
	if n, err := response.Write([]byte(strings.Repeat("x", mcpResponseLimit))); err != nil || n != mcpResponseLimit {
		t.Fatalf("write at limit = %d, %v", n, err)
	}
	if n, err := response.Write([]byte("x")); n != 0 || err == nil {
		t.Fatalf("write past limit = %d, %v", n, err)
	}
	if text, err := response.text(); text != "" || err == nil || !strings.Contains(err.Error(), "1048576-byte limit") {
		t.Fatalf("oversize text = %q, error = %v", text, err)
	}
	if _, err := response.Write([]byte("")); !errors.Is(err, response.err) {
		t.Fatalf("later write error = %v, want %v", err, response.err)
	}
}
