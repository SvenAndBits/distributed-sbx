package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// Logging in.
//
// These are the only endpoints outside the gate, so what each one does without
// a token is the whole security boundary and is worth reading closely:
//
//   - GET  /api/auth/state    — says whether you are logged in. Nothing else.
//   - POST /api/auth/password — the password. Returns a token.
//   - POST /api/auth/logout   — drops the session the token stands for.

// Prefix is where these endpoints are mounted.
const Prefix = "/api/auth/"

// maxBody is the largest request any of these will read. Generous for a
// registration response and nowhere near enough to be worth sending on purpose,
// which matters because an unauthenticated caller decides how much of this the
// hub holds in memory.
const maxBody = 64 << 10

// Auth is everything the hub needs to know who is asking: the endpoints below,
// the gate in front of everything else, and the tickets a socket presents.
//
// The zero value is not usable; call New.
type Auth struct {
	// Sessions is the gate, and what a login opens.
	Sessions Sessions

	// Tickets is how an attach socket is authorised.
	Tickets *Tickets

	// Config is who the hub is and which origins it answers.
	Config Config

	store    *store.Store
	attempts *Attempts
}

// New builds the hub's way in. It fails only on a configuration that could
// never work.
func New(hubStore *store.Store, config Config) (*Auth, error) {
	if err := config.Check(); err != nil {
		return nil, err
	}

	return &Auth{
		Sessions: Sessions{Store: hubStore},
		Tickets:  NewTickets(),
		Config:   config,
		store:    hubStore,
		attempts: NewAttempts(),
	}, nil
}

// State is what the login screen needs to know before it draws anything.
type State struct {
	Authenticated bool `json:"authenticated"`
}

// Session is a login, as the app is told about it.
type Session struct {
	Token string `json:"token"`
	// ExpiresIn is how many seconds the token is good for, so that an app can
	// decide to ask again before being refused.
	ExpiresIn int `json:"expiresIn"`
}

// Handler is the /api/auth/… endpoints, gate included where it belongs.
func (a *Auth) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET "+Prefix+"state", a.state)
	mux.HandleFunc("POST "+Prefix+"password", a.password)
	mux.HandleFunc("POST "+Prefix+"logout", a.logout)

	return mux
}

func (a *Auth) state(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, State{Authenticated: a.Sessions.LoggedIn(r)})
}

func (a *Auth) password(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Password string `json:"password"`
	}
	if !read(w, r, &asked) {
		return
	}

	stored, err := a.store.OperatorPasswordHash(r.Context())
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError,
			Problem{Error: "the hub could not read its own password"})

		return
	}

	correct, err := a.attempts.Take(r.Context(), func() bool {
		return stored != "" && VerifyPassword(asked.Password, stored)
	})
	switch {
	case errors.Is(err, ErrBusy):
		WriteJSON(w, http.StatusTooManyRequests, Problem{Error: ErrBusy.Error()})

		return
	case err != nil:
		// The request went away while it was queued. Nobody is listening.
		return
	case !correct:
		// One message for a wrong password and for a hub with no operator: the
		// difference is not something a caller at this door gets to learn.
		WriteJSON(w, http.StatusUnauthorized, Problem{Error: "that is not the password"})

		return
	}

	a.logIn(w, r)
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	if err := a.Sessions.Close(r.Context(), Presented(r)); err != nil {
		WriteJSON(w, http.StatusInternalServerError, Problem{Error: "could not log out"})

		return
	}

	// Cleared whether or not this caller was using one: a logout that leaves a
	// cookie behind is a logout the next request undoes.
	ClearCookie(w)

	WriteJSON(w, http.StatusOK, State{Authenticated: false})
}

func (a *Auth) logIn(w http.ResponseWriter, r *http.Request) {
	token, err := a.Sessions.Open(r.Context())
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError, Problem{Error: "could not open a session"})

		return
	}

	SetCookie(w, token)

	WriteJSON(w, http.StatusOK, Session{
		Token:     token,
		ExpiresIn: int(SessionLifetime.Seconds()),
	})
}

// body reads a bounded request body, answering the caller if it is too large.
func body(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		WriteJSON(w, http.StatusRequestEntityTooLarge,
			Problem{Error: fmt.Sprintf("could not read request body (limit %d bytes)", maxBody)})

		return nil, false
	}

	return raw, true
}

// read decodes a JSON body into target.
//
// A body that is not JSON is an empty object rather than an error: every
// endpoint here has an answer for a request that says nothing, and it is the
// same answer as for one that says the wrong thing.
func read(w http.ResponseWriter, r *http.Request, target any) bool {
	raw, ok := body(w, r)
	if !ok {
		return false
	}

	_ = json.Unmarshal(raw, target)

	return true
}
