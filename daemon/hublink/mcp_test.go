package hublink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMCPControlUsesTransferAndForwardsTopic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			if r.URL.Path != "/mcp/tools" || r.URL.Query().Get("topicId") != "topic & other" {
				t.Errorf("URL = %s", r.URL)
			}
			_, _ = w.Write([]byte(`{"tools":[]}`))
			return
		}
		var request struct {
			TopicID, Name string
			Arguments     json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/mcp/calls" || request.TopicID != "caller" || request.Name != "list_topics" || string(request.Arguments) != `{}` {
			t.Errorf("request=%+v path=%s", request, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()
	// The ordinary control client is deliberately absent: MCP must use transfer.
	control := &Control{transfer: server.Client(), baseURL: server.URL}
	if result, err := control.MCP(t.Context(), "topic & other", "", nil); err != nil || string(result) != `{"tools":[]}` {
		t.Fatalf("result=%s err=%v", result, err)
	}
	if result, err := control.MCP(t.Context(), "caller", "list_topics", json.RawMessage(`{}`)); err != nil || string(result) != `{"content":[{"type":"text","text":"ok"}]}` {
		t.Fatalf("result=%s err=%v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := control.MCP(ctx, "caller", "", nil); err == nil {
		t.Fatal("ignored cancellation")
	}
	if MCPCallTimeout <= 5*time.Minute {
		t.Fatal("timeout excludes approval window")
	}
}

func TestMCPControlRetainsErrorsAndTheResponseLimit(t *testing.T) {
	for _, test := range []struct {
		name, tool, body, want string
		status                 int
	}{
		{"tool error", "list_topics", `{"content":[{"type":"text","text":"catalog unavailable"}],"isError":true}`, "", http.StatusOK},
		{"refused", "list_topics", `{"error":"MCP is disabled"}`, "MCP is disabled", http.StatusForbidden},
		{"response limit", "list_topics", `{"text":"` + strings.Repeat("x", controlBodyLimit) + `"}`, "exceeded 1048576 bytes", http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/mcp/calls" || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("request: %s %s %s", r.Method, r.URL, r.Header.Get("Content-Type"))
				}
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.body)
			}))
			t.Cleanup(server.Close)
			control := &Control{transfer: server.Client(), baseURL: server.URL}
			result, err := control.MCP(t.Context(), "caller", test.tool, json.RawMessage(`{}`))
			if test.want == "" {
				if err != nil || string(result) != test.body {
					t.Fatalf("tool error result: %s %v", result, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error: %v", err)
			}
			if test.status == http.StatusForbidden {
				var refusal *ResponseError
				if !errors.As(err, &refusal) || refusal.StatusCode != test.status {
					t.Fatalf("refusal: %v", err)
				}
			}
		})
	}
}
