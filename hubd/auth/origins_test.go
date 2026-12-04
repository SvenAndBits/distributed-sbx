package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// The allowlist is the only thing standing between a page the operator did not
// open and the hub's answers, so what it lets through is worth writing down.

// answered is a handler that says it was reached, so a refusal is
// distinguishable from a pass.
var answered = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusTeapot)
})

func TestACallerWithNoOriginIsJudgedOnItsCredentialAlone(t *testing.T) {
	t.Parallel()

	// A node, curl, or this test suite: not a browser, so there is no origin to
	// weigh and nothing for the allowlist to say.
	config := auth.Config{Origins: []string{"https://app.example"}}

	response := ask(t, config, http.MethodGet, "")

	if response.Code != http.StatusTeapot {
		t.Fatalf("a caller with no origin was refused: %d", response.Code)
	}
}

func TestAPageOnTheConfiguredOriginIsAnswered(t *testing.T) {
	t.Parallel()

	config := auth.Config{Origins: []string{"https://app.example"}}

	response := ask(t, config, http.MethodGet, "https://app.example")

	if response.Code != http.StatusTeapot {
		t.Fatalf("the configured origin was refused: %d", response.Code)
	}
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Fatalf("the answer was not addressed to the caller: %q", got)
	}
	if got := response.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("the answer did not vary by origin: %q", got)
	}
}

// A browser hands a cross-origin page only the handful of response headers
// CORS safelists, and ETag is not one of them: without this the app can read
// a file it can never name a version for, and the save that follows has no
// precondition to send.
func TestTheETagIsReadableByThePage(t *testing.T) {
	t.Parallel()

	config := auth.Config{Origins: []string{"https://app.example"}}

	response := ask(t, config, http.MethodGet, "https://app.example")

	if got := response.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(got, "ETag") {
		t.Fatalf("Access-Control-Expose-Headers = %q, want ETag among them", got)
	}
}

func TestRangeRequestsAndMetadataAreAvailableOnlyToAllowedOrigins(t *testing.T) {
	t.Parallel()
	config := auth.Config{Origins: []string{"https://app.example"}}
	for _, origin := range []string{"https://app.example", "app://distributed", "https://evil.example"} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/api/nodes/n/files/content", nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("Access-Control-Request-Method", http.MethodGet)
		request.Header.Set("Access-Control-Request-Headers", "range, if-range")
		response := httptest.NewRecorder()
		config.CORS(answered).ServeHTTP(response, request)
		if origin == "https://evil.example" {
			if response.Code != http.StatusForbidden || response.Header().Get("Access-Control-Allow-Headers") != "" {
				t.Fatalf("foreign preflight = %d, %v", response.Code, response.Header())
			}
			continue
		}
		if response.Code != http.StatusNoContent {
			t.Fatalf("%s: preflight = %d", origin, response.Code)
		}
		if got := response.Header().Get("Access-Control-Allow-Headers"); got != "Authorization, Content-Type, Range, If-Range" {
			t.Errorf("%s: allowed headers = %q", origin, got)
		}
		if got := response.Header().Get("Access-Control-Expose-Headers"); got != "ETag, Content-Range, Accept-Ranges" {
			t.Errorf("%s: exposed headers = %q", origin, got)
		}
	}
}

func TestAPageSomewhereElseIsRefusedBeforeTheHandler(t *testing.T) {
	t.Parallel()

	config := auth.Config{Origins: []string{"https://app.example"}}

	response := ask(t, config, http.MethodGet, "https://app.example.evil")

	if response.Code != http.StatusForbidden {
		t.Fatalf("a foreign origin reached the handler: %d", response.Code)
	}
	// Even the refusal has to vary: a cache that reused it for the allowed
	// origin would lock the app out of its own hub.
	if got := response.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("the refusal did not vary by origin: %q", got)
	}
}

func TestAHubWithNoOriginsAnswersNoBrowserAtAll(t *testing.T) {
	t.Parallel()

	response := ask(t, auth.Config{}, http.MethodGet, "https://app.example")

	if response.Code != http.StatusForbidden {
		t.Fatalf("a hub with no origins answered a browser: %d", response.Code)
	}
}

func TestAPreflightNamesEveryMethodTheAppUses(t *testing.T) {
	t.Parallel()

	config := auth.Config{Origins: []string{"https://app.example"}}

	request := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/api/topic-views/n/t", nil)
	request.Header.Set("Origin", "https://app.example")
	request.Header.Set("Access-Control-Request-Method", http.MethodPut)
	response := httptest.NewRecorder()
	config.CORS(answered).ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("the preflight was not answered: %d", response.Code)
	}

	allowed := response.Header().Get("Access-Control-Allow-Methods")
	// Every verb the client sends. A missing one is invisible in Go's own tests
	// and fatal in a browser, which refuses the request before it is made.
	for _, method := range []string{
		http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
	} {
		if !strings.Contains(allowed, method) {
			t.Errorf("the preflight does not allow %s: %q", method, allowed)
		}
	}

	if got := response.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(
		got, "Authorization",
	) {
		t.Errorf("the preflight does not allow the bearer token: %q", got)
	}
}

// The session is a cookie the browser attaches by itself, so the hub has to
// say it will carry credentials — and it has to name the origin exactly,
// because a browser refuses to pair credentials with a wildcard.
func TestAnAllowedOriginIsToldCredentialsAreCarried(t *testing.T) {
	t.Parallel()

	config := auth.Config{Origins: []string{"https://app.example"}}

	response := ask(t, config, http.MethodGet, "https://app.example")

	if got := response.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Errorf("Access-Control-Allow-Credentials = %q, want true", got)
	}
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Errorf("Access-Control-Allow-Origin = %q, want the exact origin", got)
	}
}

// And an origin nobody listed is told nothing at all — which is also what
// stops a page elsewhere using the cookie the browser would happily attach.
func TestAnUnlistedOriginIsOfferedNoCredentials(t *testing.T) {
	t.Parallel()

	config := auth.Config{Origins: []string{"https://app.example"}}

	response := ask(t, config, http.MethodGet, "https://somewhere.else")

	if got := response.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Errorf("the hub offered to carry credentials for an unlisted origin: %q", got)
	}
	if response.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", response.Code)
	}
}

func TestTheDesktopAppIsAnsweredWithoutBeingConfigured(t *testing.T) {
	t.Parallel()

	// No origins at all: an operator who installed the desktop app never had an
	// origin to configure, and the app's own are minted by the webview — one
	// host per hub profile, which is why the host is not a fixed name.
	for _, origin := range []string{"app://distributed", "app://hub-0a1b2c3d", "app://x:8080"} {
		response := ask(t, auth.Config{}, http.MethodGet, origin)

		if response.Code != http.StatusTeapot {
			t.Errorf("the desktop app was refused from %s: %d", origin, response.Code)
		}
		if got := response.Header().Get("Access-Control-Allow-Origin"); got != origin {
			t.Errorf("allow-origin = %q, want %q", got, origin)
		}
		if got := response.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
			t.Errorf("the desktop app was offered no credentials: %q", got)
		}
	}
}

func TestSomethingMerelyNamedLikeTheDesktopAppIsStillRefused(t *testing.T) {
	t.Parallel()

	// The scheme is what makes an origin the desktop app's. A web origin named
	// like it is not the app, and a bare `app://` names no page at all.
	for _, origin := range []string{
		"https://distributed",
		"app://",
		"https://evil.example",
	} {
		if response := ask(t, auth.Config{}, http.MethodGet, origin); response.Code != http.StatusForbidden {
			t.Errorf("%s was answered: %d", origin, response.Code)
		}
	}
}

// ask puts one request through the wrapper and reports what came back.
func ask(t *testing.T, config auth.Config, method, origin string) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequestWithContext(t.Context(), method, "/api/nodes", nil)
	if origin != "" {
		request.Header.Set("Origin", origin)
	}

	response := httptest.NewRecorder()
	config.CORS(answered).ServeHTTP(response, request)

	return response
}
