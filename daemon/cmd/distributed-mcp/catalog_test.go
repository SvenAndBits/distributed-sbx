package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPStdioKeepsTheResponseLimitAndErrors(t *testing.T) {
	const guidanceBytes = 63 << 10
	const phaseCount = 67
	phases := make([]string, phaseCount)
	for i := range phases {
		phases[i] = fmt.Sprintf(`{"id":"sph_%d","name":"Phase %d","guidance":"%s","progress":false,"position":%d,"usage":0}`, i, i, strings.Repeat("x", guidanceBytes), i)
	}
	catalog := "[" + strings.Join(phases, ",") + "]"
	encodedCatalog, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	result := `{"content":[{"type":"text","text":` + string(encodedCatalog) + `}]}`
	if len(result) <= maxMCPBytes {
		t.Fatalf("fixture does not cross the stdio response limit: %d", len(result))
	}
	for _, test := range []struct {
		name, tool, body, want string
		status                 int
	}{
		{"response limit", "list_topics", result, "node MCP response exceeds", http.StatusOK},
		{"HTTP error", "list_topics", `{"error":"MCP revoked"}`, "MCP revoked", http.StatusForbidden},
		{"invalid JSON", "list_topics", `{`, "node MCP API returned invalid JSON", http.StatusOK},
		{"tool error", "list_topics", `{"content":[{"type":"text","text":"catalog unavailable"}],"isError":true}`, "", http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer mcp_topic" {
					t.Error("missing topic bearer")
				}
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			t.Cleanup(server.Close)
			response := callCatalogToolOverStdio(t, server.URL, test.tool)
			if test.want == "" {
				if response.Error != nil || string(response.Result) != test.body {
					t.Fatalf("catalog result: %d bytes, error %+v", len(response.Result), response.Error)
				}
			} else {
				var failure struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
					IsError bool `json:"isError"`
				}
				if err := json.Unmarshal(response.Result, &failure); err != nil {
					t.Fatal(err)
				}
				if response.Error != nil || !failure.IsError || len(failure.Content) != 1 || !strings.Contains(failure.Content[0].Text, test.want) {
					t.Fatalf("MCP error: %+v, RPC error: %+v", failure, response.Error)
				}
			}
		})
	}
}

type catalogToolResponse struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func callCatalogToolOverStdio(t *testing.T, endpoint, name string) catalogToolResponse {
	t.Helper()
	stdin, input := io.Pipe()
	stdout, output := io.Pipe()
	t.Cleanup(func() { _ = input.Close(); _ = stdin.Close(); _ = output.Close(); _ = stdout.Close() })
	done := make(chan error, 1)
	go func() { done <- serve(t.Context(), stdin, output, endpoint, "mcp_topic") }()
	written := make(chan error, 1)
	go func() {
		_, err := fmt.Fprintf(input, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":%q}}\n", name)
		written <- err
	}()
	decoder := json.NewDecoder(stdout)
	var result catalogToolResponse
	for range 2 {
		var response catalogToolResponse
		if err := decoder.Decode(&response); err != nil {
			t.Fatal(err)
		}
		if response.ID == 2 {
			result = response
		}
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if result.ID != 2 {
		t.Fatal("missing tool result")
	}
	return result
}
