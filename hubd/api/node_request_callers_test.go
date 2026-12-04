package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
)

func TestNodeRequestHelpersPreserveDiagnostics(t *testing.T) {
	for _, helper := range []string{"ask", "sendJSON"} {
		t.Run(helper, func(t *testing.T) {
			call := func(ctx context.Context, a *API, base string) error {
				node := nodes.Connected{BaseURL: base, Token: "test-token"}
				var into map[string]string
				switch helper {
				case "ask":
					return a.ask(ctx, node, "/diagnostics", &into)
				default:
					return a.sendJSON(ctx, node, http.MethodGet, "/diagnostics", nil, &into)
				}
			}
			t.Run("request creation", func(t *testing.T) {
				base := "http://%"
				_, want := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/diagnostics", nil)
				err := call(t.Context(), &API{}, base)
				if want == nil || err == nil || err.Error() != want.Error() {
					t.Fatalf("request error = %v, want %v", err, want)
				}
			})
			t.Run("transport", func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					panic(http.ErrAbortHandler)
				}))
				defer server.Close()
				err := call(t.Context(), &API{Client: server.Client()}, server.URL)
				transport, ok := err.(*url.Error) //nolint:errorlint // The helper contract requires a raw transport error, not a wrapper.
				want := (&url.Error{Op: "Get", URL: server.URL + "/diagnostics", Err: io.EOF}).Error()
				if !ok || transport.Op != "Get" || transport.URL != server.URL+"/diagnostics" || !errors.Is(err, io.EOF) || err.Error() != want {
					t.Fatalf("transport error = %v, want raw %s", err, want)
				}
			})
			for _, response := range []struct {
				name, body, want string
				status           int
				truncated        bool
			}{
				{name: "refusal without body", status: http.StatusConflict, want: "node returned HTTP 409"},
				{name: "refusal with body", status: http.StatusConflict, body: "refused", want: "node returned HTTP 409"},
				{name: "truncated read", status: http.StatusOK, body: "{", truncated: true, want: "read node response: unexpected EOF"},
				{name: "malformed JSON", status: http.StatusOK, body: "{", want: "decode node response: unexpected end of JSON input"},
			} {
				t.Run(response.name, func(t *testing.T) {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.Method != http.MethodGet || r.URL.Path != "/diagnostics" || r.Header.Get("Authorization") != "Bearer test-token" {
							t.Errorf("unexpected request: %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
						}
						if response.truncated {
							w.Header().Set("Content-Length", "10")
						}
						w.WriteHeader(response.status)
						_, _ = w.Write([]byte(response.body))
					}))
					defer server.Close()
					err := call(t.Context(), &API{Client: server.Client()}, server.URL)
					want := response.want
					if helper == "sendJSON" && response.status == http.StatusConflict && response.body != "" {
						want += ": " + response.body
					}
					if err == nil || err.Error() != want {
						t.Fatalf("error = %v, want %q", err, want)
					}
					if response.truncated && !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatalf("read cause lost: %v", err)
					}
					if response.name == "malformed JSON" {
						var syntax *json.SyntaxError
						if !errors.As(err, &syntax) {
							t.Fatalf("decode cause lost: %v", err)
						}
					}
				})
			}
		})
	}
}
