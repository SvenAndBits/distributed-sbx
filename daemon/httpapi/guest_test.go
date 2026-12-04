package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// guestPair is one API server behind two listeners: the loopback one that
// serves the hub's routes, and the guest-facing one that serves the guest API
// alone. The same pairing the daemon makes.
func guestPair(t *testing.T) (main, guest *httptest.Server) {
	t.Helper()

	server := nodeAPI(t, nil)

	main = httptest.NewServer(server.Handler())
	t.Cleanup(main.Close)

	guest = httptest.NewServer(server.GuestHandler())
	t.Cleanup(guest.Close)

	return main, guest
}

// The guest listener serves nothing of the hub's. The hub-token routes are not
// registered on it, so the credential a guest holds is not a near miss away
// from opening a terminal with the machine's whole environment in it.
func TestTheGuestListenerHasNoHubPlane(t *testing.T) {
	main, guest := guestPair(t)

	type route struct{ method, path string }
	terminals := []route{
		{http.MethodPost, "/topics/tpc_guest/terminals"},
		{http.MethodGet, "/topics/tpc_guest/terminals"},
		{http.MethodGet, "/terminals"},
	}
	// Present on the main listener, so the absence below is about this listener
	// rather than about a route that does not exist anywhere.
	var inventory protocol.Inventory
	decodeBody(t, do(t, main, http.MethodGet, "/inventory", nil), http.StatusOK, &inventory)
	for _, route := range terminals {
		if resp := do(t, main, route.method, route.path, nil); resp.StatusCode == http.StatusNotFound {
			t.Errorf("%s %s on the main listener = 404, want it routed", route.method, route.path)
		}
	}

	hub := append([]route{
		{http.MethodGet, "/inventory"},
		{http.MethodGet, "/health"},
		{http.MethodGet, "/files?path=/"},
	}, terminals...)
	for _, route := range hub {
		resp := doAs(t, guest, testToken, route.method, route.path, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s on the guest listener = %d, want 404",
				route.method, route.path, resp.StatusCode)
		}
	}
}

// The node's own token is not a topic's bearer, so it opens nothing on the
// guest listener either: a guest that stole it off the machine is not
// authenticated for the guest API.
func TestTheGuestListenerRefusesTheNodeToken(t *testing.T) {
	_, guest := guestPair(t)

	for _, token := range []string{"", testToken, "tok_nobody-issued-this"} {
		resp := doAs(t, guest, token, http.MethodGet, "/vault/profiles", nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET /vault/profiles with %s = %d, want 401",
				describeToken(token), resp.StatusCode)
		}
	}
}

// Neither listener serves an agent session route, whatever credential is
// presented.
func TestTheNodeServesNoSessionRoutes(t *testing.T) {
	main, guest := guestPair(t)

	type route struct{ method, path string }
	for _, route := range []route{
		{http.MethodPost, "/sessions"},
		{http.MethodGet, "/sessions"},
		{http.MethodDelete, "/sessions?topic=tpc_guest"},
		{http.MethodGet, "/sessions/ses_1/creation"},
		{http.MethodPost, "/sessions/ses_1/move"},
		{http.MethodPost, "/sessions/ses_1/end"},
		{http.MethodPost, "/sessions/ses_1/resume"},
		{http.MethodGet, "/runtimes/rnt_1/attach"},
		{http.MethodGet, "/session"},
		{http.MethodGet, "/session/fleet"},
		{http.MethodPost, "/session/vault/terraform"},
		{http.MethodPost, "/session/spawn"},
		{http.MethodPost, "/session/ses_1/input"},
		{http.MethodDelete, "/session/ses_1"},
		{http.MethodPost, "/session/name"},
		{http.MethodPost, "/session/label"},
		{http.MethodGet, "/session/phases"},
		{http.MethodPost, "/session/attention"},
		{http.MethodPost, "/session/cwd"},
		{http.MethodPost, "/session/conversation"},
		{http.MethodPost, "/session/notices"},
		{http.MethodGet, "/session/env"},
	} {
		for name, listener := range map[string]*httptest.Server{"main": main, "guest": guest} {
			resp := do(t, listener, route.method, route.path, nil)
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s on the %s listener = %d, want 404",
					route.method, route.path, name, resp.StatusCode)
			}
		}
	}
}
