package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// `GET /api/hub/hello` is the one endpoint outside the gate that says anything
// about this hub, and it exists so that a node on the same machine can find it
// without a browser and without a login.
//
// Its whole security boundary is one line: it answers a connection that arrived
// over loopback, and nothing else. The container image binds 0.0.0.0 by default,
// so an unauthenticated version banner on every interface would be the announcing
// half of a discovery mechanism this project deliberately declines to build —
// switched on by accident, for everybody who runs the image.
//
// "Arrived over loopback" is not the same as "the caller is on this machine",
// and the difference is the deployment this project recommends: a reverse proxy
// on the same host makes every request local, so the banner is then reachable
// from wherever the proxy is. That is accepted rather than overlooked. What is
// behind this door is the product's name, its version, and an address the hub's
// own Nodes screen prints for an operator to paste; the password is what the
// probe asks for next, and this never sees one.

// greeter is a hub with a public URL, built here rather than with newHub because
// what these tests are about is what it says about itself.
func greeter(t *testing.T, publicURL string) *api.API {
	t.Helper()

	db := storetest.Open(t)

	way, err := auth.New(db, auth.Config{Origins: []string{appOrigin}})
	if err != nil {
		t.Fatalf("build the way in: %v", err)
	}

	hub := &api.API{
		Store:     db,
		Nodes:     &fleet{connected: map[string]nodes.Connected{}},
		Auth:      way,
		PublicURL: publicURL,
		Version:   "2.1.0",
	}
	t.Cleanup(hub.Stop)

	return hub
}

// ask makes the request as it would arrive from `from`, through the whole
// handler rather than at the function.
func ask(t *testing.T, hub *api.API, from string) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequestWithContext(
		t.Context(), http.MethodGet, "/api/hub/hello", nil,
	)
	request.RemoteAddr = from

	recorder := httptest.NewRecorder()
	hub.Handler().ServeHTTP(recorder, request)

	return recorder
}

func TestHelloAnswersACallerOnThisMachine(t *testing.T) {
	hub := greeter(t, "https://hub.example")

	for _, from := range []string{"127.0.0.1:51234", "[::1]:51234"} {
		recorder := ask(t, hub, from)
		if recorder.Code != http.StatusOK {
			t.Fatalf("from %s: status %d, want 200", from, recorder.Code)
		}

		var said api.Hello
		if err := json.Unmarshal(recorder.Body.Bytes(), &said); err != nil {
			t.Fatalf("unreadable answer %q: %v", recorder.Body, err)
		}

		if said.Product != api.Product {
			t.Errorf("product = %q, want %q", said.Product, api.Product)
		}
		if said.Version != "2.1.0" {
			t.Errorf("version = %q, want 2.1.0", said.Version)
		}
		if said.EnrollURL != "wss://hub.example/enroll" {
			t.Errorf("enrollUrl = %q, want the socket a node dials", said.EnrollURL)
		}
	}
}

// Not forbidden — not found. A caller whose connection did not come over
// loopback learns exactly what they would learn from a port with nothing behind
// it.
func TestHelloSaysNothingToAConnectionFromElsewhere(t *testing.T) {
	hub := greeter(t, "https://hub.example")

	for _, from := range []string{"10.0.0.4:51234", "203.0.113.7:443", "[2001:db8::1]:80"} {
		recorder := ask(t, hub, from)
		if recorder.Code != http.StatusNotFound {
			t.Errorf("from %s: status %d, want 404", from, recorder.Code)
		}
		if body := recorder.Body.String(); strings.Contains(body, api.Product) {
			t.Errorf("from %s: the answer named the product: %s", from, body)
		}
	}
}

// A hub whose operator never set --public-url still answers. On the machine the
// hub is running on, the loopback address the prober already has is the right
// one, and refusing to say hello because nobody configured a public name would
// take the browser out of exactly the install that needs it least.
func TestHelloAnswersWithoutAPublicURL(t *testing.T) {
	recorder := ask(t, greeter(t, ""), "127.0.0.1:51234")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", recorder.Code)
	}

	var said api.Hello
	if err := json.Unmarshal(recorder.Body.Bytes(), &said); err != nil {
		t.Fatalf("unreadable answer %q: %v", recorder.Body, err)
	}
	if said.EnrollURL != "" {
		t.Errorf("enrollUrl = %q, want nothing", said.EnrollURL)
	}
	if said.Product != api.Product {
		t.Errorf("product = %q, want it to say what this is anyway", said.Product)
	}
}

// The gate is the thing being stepped around, so it is worth proving that
// stepping around it went no further than this one path: `GET /api/hub` is
// behind it, and is what an operator's browser asks.
func TestTheRestOfTheHubIsStillBehindTheGate(t *testing.T) {
	hub := greeter(t, "https://hub.example")

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/hub", nil)
	request.RemoteAddr = "127.0.0.1:51234"

	recorder := httptest.NewRecorder()
	hub.Handler().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/hub from loopback: status %d, want 401", recorder.Code)
	}
}
