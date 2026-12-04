package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// The logged-in operator, two ways: a cookie for browsers, a bearer token for
// everything that is not one.
//
// The cookie is the one that matters. The app and the hub are deployed as
// `app.distributed.<domain>` and `hub.distributed.<domain>` — different
// origins, but the same *site*, because cookie scope is decided by registrable
// domain and ignores the port and the subdomain. So an ordinary first-party
// `SameSite=Lax` cookie reaches the hub, with nothing for a browser's
// third-party cookie policy to object to. Locally the same holds for
// `127.0.0.1:5173` and `127.0.0.1:29300`.
//
// HttpOnly is the point of preferring it: no script on the page can read the
// credential, which a token in local storage cannot say. What that costs is
// CSRF, since the browser now attaches it by itself — and that is already
// answered, by the origin allowlist in origins.go, which refuses an unlisted
// origin on every method before a handler ever runs.
//
// The bearer token stays for callers that are not browsers and have no cookie
// jar: curl, the end-to-end suites, the CLI. Both are the same session; they
// differ only in how the request carries it.
//
// The one thing that can carry neither is the WebSocket constructor — no
// header, and in the desktop app no jar either, because the socket is opened by
// the renderer while its requests go through Electron's main process. That is what tickets.go is
// for.

// cookieName is what the session travels as. Prefixed, because a browser is
// then the one enforcing that it was set with Secure and Path=/ from this host
// rather than injected by something on a neighbouring subdomain.
const cookieName = "__Host-distributed_session"

// SessionLifetime is how long a login lasts. Long: the operator is one person
// with a phone, and being asked to log in again every week is how a password
// ends up somewhere convenient.
const SessionLifetime = 30 * 24 * time.Hour

// Sessions opens, checks and closes operator logins.
type Sessions struct {
	Store *store.Store
}

// Open logs the operator in and returns the token that says so.
func (s Sessions) Open(ctx context.Context) (string, error) {
	token, err := s.Store.CreateOperatorSession(ctx, SessionLifetime)
	if err != nil {
		return "", fmt.Errorf("open session: %w", err)
	}

	return token, nil
}

// Valid is whether this token stands for a logged-in operator.
//
// A store that cannot be read is not a login. There is nothing else this could
// return — the caller is a middleware whose only two answers are "carry on" and
// "401" — and a hub whose database has gone is going to say so loudly elsewhere.
func (s Sessions) Valid(ctx context.Context, token string) bool {
	if token == "" {
		return false
	}

	valid, err := s.Store.OperatorSessionValid(ctx, token)

	return err == nil && valid
}

// Close logs a token out. An unknown token is not an error: logging out twice
// is a thing browsers do.
func (s Sessions) Close(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}

	if err := s.Store.CloseOperatorSession(ctx, token); err != nil {
		return fmt.Errorf("close session: %w", err)
	}

	return nil
}

// LoggedIn is whether the request carries a live session.
func (s Sessions) LoggedIn(r *http.Request) bool {
	return s.Valid(r.Context(), Presented(r))
}

// Presented is the session a request carries, however it carries it: the
// cookie a browser attached, or the header everything else sets.
//
// The cookie is read first. A browser that has both — because it logged in
// before this hub set cookies, and the app has not been reloaded since — should
// be answered on the newer of the two.
func Presented(r *http.Request) string {
	if cookie, err := r.Cookie(cookieName); err == nil && cookie.Value != "" {
		return cookie.Value
	}

	return Bearer(r)
}

// SetCookie puts a session in the browser's hands.
//
// Secure is unconditional, and is not a claim that this hub is behind TLS: a
// browser accepts a Secure cookie from a loopback address over plain http —
// which is the local case — and refuses one from anywhere else, which is the
// deployment. That is the rule wanted in both places, so there is nothing here
// to configure and nothing to get wrong.
//
// The __Host- prefix makes the browser enforce the rest: set from this host
// only, Path=/, no Domain, so a neighbour on another subdomain cannot write a
// cookie of this name that the hub would then read.
func SetCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(SessionLifetime.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookie takes it back. The attributes have to match the ones it was set
// with, or the browser keeps the old one alongside this one.
func ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// Gate refuses anything that does not carry a live session token.
func (s Sessions) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.LoggedIn(r) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			WriteJSON(w, http.StatusUnauthorized, Problem{Error: "log in first"})

			return
		}

		next.ServeHTTP(w, r)
	})
}

// Bearer is the token a request carries, or empty if it carries none.
func Bearer(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if len(header) < len("Bearer ") || !strings.EqualFold(header[:len("Bearer ")], "bearer ") {
		return ""
	}

	return strings.TrimSpace(header[len("Bearer "):])
}

// Problem is how this package says no.
type Problem struct {
	Error string `json:"error"`
}

// WriteJSON writes a JSON response with a status.
//
// An encoding failure past the header is not recoverable — the status is
// already on the wire — so it ends the response rather than pretending.
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, "the hub could not encode its own answer", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprint(len(encoded)))
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}
