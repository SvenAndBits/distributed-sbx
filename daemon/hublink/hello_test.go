package hublink_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

// The name a hub calls itself is written down in two places — hubd/api.Product
// and the constant a probe is checked against — because the node daemon does
// not import the hub. Two hand-maintained views of one string, the way the
// protocol structs are, and this is what keeps them one string.
func TestTheProductNameIsTheSameOnBothSides(t *testing.T) {
	if hublink.HubProduct != api.Product {
		t.Errorf("HubProduct = %q, want %q", hublink.HubProduct, api.Product)
	}
}

func TestTheDefaultPortIsTheHubsOwn(t *testing.T) {
	if want := net.JoinHostPort("127.0.0.1", hublink.DefaultHubPort); api.DefaultAddr != want {
		t.Errorf("api.DefaultAddr = %q, want %q", api.DefaultAddr, want)
	}
}

// answering is a server that answers the hello with this document.
func answering(t *testing.T, answer string) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/hub/hello" {
			http.NotFound(w, r)

			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)

	return server.URL
}

func TestAskHelloReadsAHubAndRefusesAnythingElse(t *testing.T) {
	hub := answering(t, `{"product":"distributed-hubd","version":"7.15.0","enrollUrl":"ws://127.0.0.1:29300/enroll"}`)

	said, err := hublink.AskHello(t.Context(), hub)
	if err != nil {
		t.Fatalf("ask a hub: %v", err)
	}
	if said.Version != "7.15.0" || said.EnrollURL != "ws://127.0.0.1:29300/enroll" {
		t.Errorf("the hub said %+v", said)
	}

	other := answering(t, `{"product":"something-else","version":"1.0.0"}`)
	if _, err := hublink.AskHello(t.Context(), other); err == nil || !strings.Contains(err.Error(), "not a hub") {
		t.Errorf("something else on the hub's port was taken for a hub: %v", err)
	}
}
