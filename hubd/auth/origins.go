package auth

import (
	"net/http"
	"net/url"
	"strings"
)

// Cross-origin requests, and which of them the hub answers.
//
// The web app is on another origin by design, so every call it makes is a
// cross-origin one and the browser will not let it read a reply the hub does
// not explicitly address to it. That is what the headers below are for.
//
// The allowlist does two jobs now, and the second one is load-bearing.
//
// It keeps a page that should not have the hub's answers from being handed
// them, which is what CORS is for. And since the session travels as a cookie
// the browser attaches by itself, it is also the CSRF defence: a request from
// an origin that is not on the list is refused here, before any handler runs,
// on every method rather than only on the preflighted ones. A page on some
// other site can still cause the browser to send the cookie; it cannot get an
// answer, and it cannot get past this.
//
// It is a configured list rather than a comparison against the Host header
// because there is no longer a single origin the hub can call its own.

// corsMaxAge is how long a browser may cache a preflight, in seconds. Ten
// minutes: long enough that a session is not mostly preflights, short enough
// that a configuration change takes effect while the operator is still looking.
const corsMaxAge = "600"

const (
	allowedMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	allowedHeaders = "Authorization, Content-Type, Range, If-Range"

	// exposedHeaders are the response headers a page on another origin may
	// read. Content-Type, Content-Length and Last-Modified are already CORS
	// safelisted. File saves need ETag; range readers also need the served
	// interval and range support, without access to any other private headers.
	exposedHeaders = "ETag, Content-Range, Accept-Ranges"
)

// desktopScheme is the scheme the desktop app serves its page from, one host
// per hub profile: `app://distributed` for the first profile and `app://hub-…`
// for the ones added after it.
//
// Every host under it is allowed without being configured, because there is
// no address here to get wrong: `app://` is a scheme no web page can be served
// from, so nothing reachable from a browser can claim an origin under it, and
// asking every operator to paste a constant of the framework into
// DISTRIBUTED_ORIGINS would be asking them to copy a constant. The host is
// not checked against a list on purpose: the app mints one per profile, and
// the hub cannot know them.
//
// This is not the credential. A request from one of these still needs a
// session, and a session in the desktop app lives in that app's own cookie
// jar — another program on the same machine gets a jar of its own and nothing
// in it.
const desktopScheme = "app"

// isDesktopOrigin is whether an origin is one the desktop app's webview gives:
// the scheme above and a host, since a bare `app://` names no page at all.
func isDesktopOrigin(origin string) bool {
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}

	return strings.EqualFold(parsed.Scheme, desktopScheme) && parsed.Host != ""
}

// Allowed is whether a request from this origin may be answered.
//
// An empty origin is not a foreign one: it is a caller that is not a browser —
// curl, the end-to-end suite, a node — and those are judged by the credential
// they present and nothing else.
func (c Config) Allowed(origin string) bool {
	if origin == "" {
		return true
	}

	for _, allowed := range c.Origins {
		if strings.EqualFold(origin, allowed) {
			return true
		}
	}

	// And the desktop app, whose origins are minted by the webview it runs in
	// rather than something an operator was ever in a position to configure.
	return isDesktopOrigin(origin)
}

// CORS wraps a handler so that browsers on the configured origins can reach it,
// and browsers elsewhere are told plainly that they cannot.
func (c Config) CORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")

		// Whether the answer is allowed to vary by origin is itself part of the
		// answer, so it is set before any branch — including the refusal, which
		// a cache must not reuse for an origin that would have been allowed.
		w.Header().Add("Vary", "Origin")

		if !c.Allowed(origin) {
			http.Error(w, "this origin is not one this hub answers", http.StatusForbidden)

			return
		}

		if origin != "" {
			// The exact origin, never `*` — which a browser refuses to pair
			// with credentials, and which would be wrong here anyway.
			w.Header().Set("Access-Control-Allow-Origin", origin)
			// Without this the browser will not attach the session cookie, and
			// will not let the page read the answer if it did.
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", exposedHeaders)
		}

		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Methods", allowedMethods)
			w.Header().Set("Access-Control-Allow-Headers", allowedHeaders)
			w.Header().Set("Access-Control-Max-Age", corsMaxAge)
			w.WriteHeader(http.StatusNoContent)

			return
		}

		next.ServeHTTP(w, r)
	})
}
