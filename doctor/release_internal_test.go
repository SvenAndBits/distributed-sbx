package doctor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// The URLs a machine with no server named asks: the tests elsewhere name a
// loopback server, so these three are asserted here as they are written.
func TestTheZeroMachineAsksGitHub(t *testing.T) {
	api, downloads, err := Machine{}.releaseSource()
	if err != nil {
		t.Fatal(err)
	}

	for got, want := range map[string]string{
		releaseURL(api, ""):       "https://api.github.com/repos/SvenAndBits/distributed-sbx/releases/latest",
		releaseURL(api, "v7.2.0"): "https://api.github.com/repos/SvenAndBits/distributed-sbx/releases/tags/v7.2.0",
		assetURL(downloads, "v7.2.0", "distributed-node_7.2.0_amd64.deb"): "https://github.com/SvenAndBits/distributed-sbx/releases/download/v7.2.0/distributed-node_7.2.0_amd64.deb",
	} {
		if got != want {
			t.Errorf("asks %s, want %s", got, want)
		}
	}
}

// With no server named, a redirect to a URL that is not https is refused and
// its target is not requested.
func TestARedirectAwayFromHTTPSIsRefused(t *testing.T) {
	var reached atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	t.Cleanup(target.Close)
	redirecting := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	t.Cleanup(redirecting.Close)

	response, err := Machine{}.get(t.Context(), redirecting.URL, "application/octet-stream")
	if err == nil {
		_ = response.Body.Close()
		t.Fatal("a redirect to plain http was followed")
	}
	if !strings.Contains(err.Error(), "which is not https") {
		t.Errorf("the refusal does not say why: %v", err)
	}
	if reached.Load() {
		t.Error("the redirect's target was requested")
	}
}
