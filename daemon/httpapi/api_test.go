package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const testToken = "tok_test"

func api(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(nodeAPI(t, nil).Handler())
	t.Cleanup(server.Close)
	return server
}

// nodeAPI is the API server itself over a real node, without a listener in
// front of it: the guest tests put two listeners on one of these.
func nodeAPI(t *testing.T, checkout *projects.Checkout) *httpapi.Server {
	t.Helper()
	n, err := node.New(node.Config{
		ID:       "nod_test",
		Endpoint: "http://127.0.0.1:7777",
		Env: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + os.Getenv("HOME"),
		},
		Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatalf("new node: %v", err)
	}
	if checkout != nil {
		n.UseProjects(checkout)
	}
	n.UseSandboxDiagnostics(func(context.Context) (protocol.SandboxDiagnostics, error) {
		return protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff}, nil
	})
	t.Cleanup(func() { _ = n.Close() })

	return &httpapi.Server{Node: n, Token: testToken, Projects: checkout}
}

func do(t *testing.T, server *httptest.Server, method, path string, body any) *http.Response {
	t.Helper()
	return doAs(t, server, testToken, method, path, body)
}

func doAs(
	t *testing.T, server *httptest.Server, token, method, path string, body any,
) *http.Response {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func decodeBody(t *testing.T, resp *http.Response, status int, into any) {
	t.Helper()
	if resp.StatusCode != status {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want %d: %s", resp.StatusCode, status, raw)
	}
	if into != nil {
		if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
			t.Fatalf("decode response: %v", err)
		}
	}
}

func tag(name string) string { return "tpc_" + strings.ReplaceAll(name, " ", "-") }

// describeToken says which credential a failure was about without printing one
// that still works.
func describeToken(token string) string {
	switch token {
	case "":
		return "no credential"
	case testToken:
		return "the node's token"
	default:
		return "a credential nobody issued"
	}
}
