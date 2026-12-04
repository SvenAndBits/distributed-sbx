package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

var (
	errNoGithubCredentials     = errors.New("no GitHub credentials are available")
	errGithubRepositoryMissing = errors.New("GitHub repository not found")
)

func githubConnectionID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	// Caller validation: connection IDs are positive database identities.
	if err != nil || id <= 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "GitHub connection ID must be a positive integer"})
		return 0, false
	}
	return id, true
}

func (a *API) githubConnectionFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrGithubConnectionMissing):
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: err.Error()})
	case errors.Is(err, store.ErrGithubConnectionDuplicate), errors.Is(err, store.ErrGithubConnectionAccount), errors.Is(err, errNoGithubCredentials):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: err.Error()})
	case errors.Is(err, store.ErrInvalidGithubConnection):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	default:
		a.fail(w, r, "could not update the GitHub connection", err)
	}
}

type renameGithubRequest struct {
	Name string `json:"name"`
}

func (a *API) renameGithub(w http.ResponseWriter, r *http.Request) {
	id, ok := githubConnectionID(w, r)
	if !ok {
		return
	}
	var asked renameGithubRequest
	if !read(w, r, &asked) {
		return
	}
	if err := a.Store.RenameGithub(r.Context(), id, asked.Name); err != nil {
		a.githubConnectionFailure(w, r, err)
		return
	}
	a.showGithub(w, r)
}

func (a *API) checkGithub(w http.ResponseWriter, r *http.Request) {
	id, ok := githubConnectionID(w, r)
	if !ok {
		return
	}
	credentials, err := a.Store.GithubCredentials(r.Context())
	if err != nil {
		a.githubConnectionFailure(w, r, err)
		return
	}
	for _, credential := range credentials {
		if credential.ID != id {
			continue
		}
		instance, err := a.githubInstance()
		if err != nil {
			a.githubConnectionFailure(w, r, err)
			return
		}
		login, err := a.githubScoped(githubAccountScope(catalogConnection{Instance: instance, ID: credential.ID, Revision: credential.Revision})).login(r.Context(), credential.Token)
		if err != nil {
			refuseGithub(w, err)
			return
		}
		auth.WriteJSON(w, http.StatusOK, struct {
			Login string `json:"login"`
		}{login})
		return
	}
	links, err := a.Store.GithubLinks(r.Context())
	if err != nil {
		a.githubConnectionFailure(w, r, err)
		return
	}
	for _, link := range links {
		if link.ID == id {
			a.githubConnectionFailure(w, r, errNoGithubCredentials)
			return
		}
	}
	a.githubConnectionFailure(w, r, store.ErrGithubConnectionMissing)
}

func (a *API) cancelDevice(w http.ResponseWriter, _ *http.Request) {
	a.forgetDevice(nil)
	w.WriteHeader(http.StatusNoContent)
}
