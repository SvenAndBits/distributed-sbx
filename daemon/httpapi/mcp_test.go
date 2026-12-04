package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
)

func TestMCPRoutesRejectHostAndRetiredCredentials(t *testing.T) {
	server := &Server{Node: &node.Node{}, Token: "hub-token"}
	guest := httptest.NewServer(server.GuestHandler())
	defer guest.Close()
	for _, token := range []string{"", "sst_retired", "hub-token", "mcp_retired"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, guest.URL+"/mcp/tools", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := guest.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("credential %q: %s", token, resp.Status)
		}
	}
	for _, body := range []string{`{"topicId":"other","name":"list_topics","arguments":{}}`, `{"name":""}`, `{} {}`} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/calls", strings.NewReader(body))
		response := httptest.NewRecorder()
		server.GuestHandler().ServeHTTP(response, req)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("accepted body %s: %d", body, response.Code)
		}
	}
	for _, path := range []string{"/mcp/tools", "/mcp/calls"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer hub-token")
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, req)
		if response.Code != http.StatusNotFound {
			t.Fatalf("MCP route exists on host listener: %s: %d", path, response.Code)
		}
	}
}
