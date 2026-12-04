package node

import (
	"context"
	"errors"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestBrowserRequestIsAttributedToTheBearersTopic(t *testing.T) {
	n := &Node{prep: map[string]*sandboxPrep{}}
	n.prep["mine"] = &sandboxPrep{status: prepReady, generation: 1}
	bearer := vaultTestCredential(t, n, n.prep["mine"], 0)
	n.prep["other"] = &sandboxPrep{status: prepReady, generation: 1}
	vaultTestCredential(t, n, n.prep["other"], 0)
	request := protocol.BrowserRequest{ID: "0123456789abcdef0123456789abcdef", URL: "https://example.com/login"}
	if err := n.RequestBrowser(t.Context(), bearer, request); !errors.Is(err, ErrBrowserUnwired) {
		t.Fatalf("unwired node: %v", err)
	}
	var got []protocol.BrowserReport
	hubFails := false
	n.UseBrowser(func(_ context.Context, report protocol.BrowserReport) error {
		if hubFails {
			return errors.New("hub refused")
		}
		got = append(got, report)
		return nil
	})
	for _, bad := range []string{"", "hub-token", "sst_retired", "vlt_unknown"} {
		if err := n.RequestBrowser(t.Context(), bad, request); !errors.Is(err, ErrVaultUnauthorized) {
			t.Fatalf("foreign bearer %q: %v", bad, err)
		}
	}
	if err := n.RequestBrowser(t.Context(), bearer, protocol.BrowserRequest{ID: "short", URL: request.URL}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid ID: %v", err)
	}
	if err := n.RequestBrowser(t.Context(), bearer, protocol.BrowserRequest{ID: request.ID, URL: "file:///etc/passwd"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid URL: %v", err)
	}
	if err := n.RequestBrowser(t.Context(), bearer, request); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TopicID != "mine" || got[0].Request != request {
		t.Fatalf("reports = %+v", got)
	}
	hubFails = true
	if err := n.RequestBrowser(t.Context(), bearer, request); err == nil || errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("hub refusal: %v", err)
	}
	// A replaced preparation retires the bearer its guest still holds.
	n.prep["mine"] = &sandboxPrep{status: prepReady, generation: 2}
	if err := n.RequestBrowser(t.Context(), bearer, request); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("replaced preparation: %v", err)
	}
}
