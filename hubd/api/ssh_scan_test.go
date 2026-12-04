package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

// The scanner itself is tested in sshkeys against a loopback server; loopback
// is exactly what the route refuses, so the route is tested for its refusals.
// No unreachable case here: it would take a name the network is trusted not to
// resolve, and a wildcarding resolver would make the test lie.
func TestScanSSHHostRefusesTheHubsOwnAddresses(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var problem struct {
		Error string `json:"error"`
	}
	for _, host := range []string{"127.0.0.1", "localhost", "169.254.169.254", "127.0.0.1:2222", "localhost:2222", "[::1]:2222", "169.254.169.254:2222", "git.example.com:0", "git.example.com:65536", ""} {
		h.call(http.MethodPost, "/api/settings/ssh/scan-host", map[string]any{"host": host}, http.StatusBadRequest, &problem)
		if !strings.HasPrefix(problem.Error, "host scan refused") {
			t.Fatalf("%q: expected the scan's refusal, got %q", host, problem.Error)
		}
	}
	var status api.HubSettingsStatus
	h.call(http.MethodGet, "/api/settings", nil, http.StatusOK, &status)
	if status.SSH.AdditionalKnownHosts != "" || status.SSH.Revision != 0 {
		t.Fatalf("a scan stores nothing: %+v", status.SSH)
	}
}
