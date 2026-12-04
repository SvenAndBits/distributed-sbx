package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// An unknown field after the stamp proves decoding passed the old 64 KiB bound
// without starting a lifecycle. Oversized stamps must fail earlier.
func TestSandboxRoutesUseScopedCommandLimit(t *testing.T) {
	s := &Server{}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		wrap    func(string) string
	}{
		{name: "probe", handler: s.sandboxProbe},
		{name: "lifecycle", handler: s.acceptLifecycle},
		{name: "inventory", handler: s.lifecycleInventory, wrap: func(stamp string) string {
			return `{"topics":[{"effectiveSandboxConfig":` + stamp + `}],"unexpected":true}`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			for _, size := range []int{96 << 10, protocol.MaxSandboxCommandBytes} {
				stamp, err := json.Marshal(protocol.EffectiveSandboxConfig{YAML: bytes.Repeat([]byte("x"), size)})
				if err != nil {
					t.Fatal(err)
				}
				body := `{"effectiveSandboxConfig":` + string(stamp) + `,"unexpected":true}`
				if tc.wrap != nil {
					body = tc.wrap(string(stamp))
				}
				contentType := "application/json"
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Content-Type", contentType)
				resp, err := server.Client().Do(request)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if err := resp.Body.Close(); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusBadRequest {
					t.Fatalf("status %d: %s", resp.StatusCode, raw)
				}
				want := "unknown field"
				if size == protocol.MaxSandboxCommandBytes {
					want = "request body too large"
				}
				if !strings.Contains(string(raw), want) {
					t.Fatalf("size %d: %s, want %s", size, raw, want)
				}
			}
		})
	}
}

func TestSandboxCommandLimitIncludesTrailingBytes(t *testing.T) {
	s := &Server{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var command protocol.LifecycleCommand
		if s.decodeWithin(w, r, &command, protocol.MaxSandboxCommandBytes) {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		name   string
		body   string
		status int
	}{
		{name: "exact bound", body: "{}" + strings.Repeat(" ", protocol.MaxSandboxCommandBytes-2), status: http.StatusNoContent},
		{name: "past bound", body: "{}" + strings.Repeat(" ", protocol.MaxSandboxCommandBytes-1), status: http.StatusBadRequest},
		{name: "second command", body: "{}{}", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := response.Body.Close(); err != nil {
					t.Error(err)
				}
			}()
			if response.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.status)
			}
		})
	}
}
