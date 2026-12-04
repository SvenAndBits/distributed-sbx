package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

// GitlabState contains only public connection metadata, never account tokens.
type GitlabState struct {
	Linked      bool               `json:"linked"`
	Connections []store.GitlabLink `json:"connections"`
}

func (a *API) showGitlab(w http.ResponseWriter, r *http.Request) {
	links, err := a.Store.GitlabLinks(r.Context())
	if err != nil {
		a.gitlabConnectionFailure(w, r, err)
		return
	}
	state := GitlabState{Connections: links}
	for _, link := range links {
		state.Linked = state.Linked || link.Present
	}
	auth.WriteJSON(w, http.StatusOK, state)
}

func gitlabConnectionID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	// Caller validation: connection IDs must be positive database identities.
	if err != nil || id <= 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "GitLab connection ID must be a positive integer"})
		return 0, false
	}
	return id, true
}

func (a *API) gitlabConnectionFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrGitlabConnectionMissing):
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: err.Error()})
	case errors.Is(err, store.ErrGitlabConnectionAccount), errors.Is(err, store.ErrGitlabConnectionDuplicate):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: err.Error()})
	case errors.Is(err, store.ErrInvalidGitlabConnection):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	default:
		a.fail(w, r, "could not update the GitLab connection", err)
	}
}

type linkGitlabRequest struct {
	Name     string `json:"name"`
	Instance string `json:"instance"`
	Token    string `json:"token" mcp:"secret"`
}

// linkGitlab verifies a PAT before saving it. Replacement is bound to the saved
// instance and numeric user ID, so a username change does not change the account.
func (a *API) linkGitlab(w http.ResponseWriter, r *http.Request) {
	var asked linkGitlabRequest
	if !read(w, r, &asked) {
		return
	}
	token := strings.TrimSpace(asked.Token)
	// Caller validation: an absent token cannot validate an account.
	if token == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "a GitLab token is needed"})
		return
	}
	id := int64(0)
	var saved *store.GitlabLink
	if r.PathValue("id") != "" {
		var ok bool
		id, ok = gitlabConnectionID(w, r)
		if !ok {
			return
		}
		links, err := a.Store.GitlabLinks(r.Context())
		if err != nil {
			a.gitlabConnectionFailure(w, r, err)
			return
		}
		for _, link := range links {
			if link.ID == id {
				saved = &link
				break
			}
		}
		// Caller validation: replacement must name an existing connection before sending its token.
		if saved == nil {
			a.gitlabConnectionFailure(w, r, store.ErrGitlabConnectionMissing)
			return
		}
		if asked.Instance == "" {
			asked.Instance = saved.Instance
		}
	} else if asked.Instance == "" {
		asked.Instance = "https://gitlab.com"
	}
	instance, err := gitlab.CanonicalInstance(asked.Instance)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	// Credential boundary: replacement must never send a token to a different instance.
	if saved != nil && instance != saved.Instance {
		a.gitlabConnectionFailure(w, r, store.ErrGitlabConnectionAccount)
		return
	}
	client, err := gitlab.New(instance, a.Client)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	user, err := client.User(r.Context(), token)
	if err != nil {
		refuseGitlab(w, err)
		return
	}
	if _, err := a.Store.SaveGitlab(r.Context(), id, instance, token, user.ID, user.Username, asked.Name); err != nil {
		a.gitlabConnectionFailure(w, r, err)
		return
	}
	a.showGitlab(w, r)
}

func refuseGitlab(w http.ResponseWriter, err error) {
	auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: err.Error()})
}

type renameGitlabRequest struct {
	Name string `json:"name"`
}

func (a *API) renameGitlab(w http.ResponseWriter, r *http.Request) {
	id, ok := gitlabConnectionID(w, r)
	if !ok {
		return
	}
	var asked renameGitlabRequest
	if !read(w, r, &asked) {
		return
	}
	if err := a.Store.RenameGitlab(r.Context(), id, asked.Name); err != nil {
		a.gitlabConnectionFailure(w, r, err)
		return
	}
	a.showGitlab(w, r)
}

func (a *API) unlinkGitlab(w http.ResponseWriter, r *http.Request) {
	id, ok := gitlabConnectionID(w, r)
	if !ok {
		return
	}
	if err := a.Store.DeleteGitlab(r.Context(), id); err != nil {
		a.gitlabConnectionFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkGitlab validates only the saved account; it does not promise repository or SSH access.
func (a *API) checkGitlab(w http.ResponseWriter, r *http.Request) {
	id, ok := gitlabConnectionID(w, r)
	if !ok {
		return
	}
	credential, err := a.Store.GitlabCredential(r.Context(), id)
	if err != nil {
		a.gitlabConnectionFailure(w, r, err)
		return
	}
	client, err := gitlab.New(credential.Instance, a.Client)
	if err != nil {
		a.gitlabConnectionFailure(w, r, err)
		return
	}
	user, err := client.User(r.Context(), credential.Token)
	if err != nil {
		refuseGitlab(w, err)
		return
	}
	// Account integrity: a check cannot report success for a different numeric user.
	if user.ID != credential.AccountID {
		a.gitlabConnectionFailure(w, r, store.ErrGitlabConnectionAccount)
		return
	}
	auth.WriteJSON(w, http.StatusOK, user)
}
