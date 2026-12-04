package api

import (
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// The projects an operator marked to keep at hand.
//
// Like the icon beside it, this is the operator's rather than GitHub's: nothing
// about a repository says whether the person looking at it works in it every
// day. It lives in the hub's database for the same reason too — it is not
// terminal state and no process has an opinion about it, and losing it costs a
// preference rather than work.
//
// There is no body on either write. Being in the table is being a favourite, so
// the repository in the path is the whole of the request.

func (a *API) listProjectFavorites(w http.ResponseWriter, r *http.Request) {
	favorites, err := a.Store.ProjectFavorites(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the project favourites", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, favorites)
}

// setProjectFavorite marks a repository, and says when it was marked. 200
// rather than 201, as the icon beside it: a repeat PUT creates nothing, and the
// answer is the mark that stands either way.
func (a *API) setProjectFavorite(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}

	stored, err := a.Store.SetProjectFavorite(r.Context(), repo)
	if err != nil {
		a.fail(w, r, "could not keep that favourite", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, stored)
}

func (a *API) clearProjectFavorite(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}

	if err := a.Store.ClearProjectFavorite(r.Context(), repo); err != nil {
		a.fail(w, r, "could not unset that favourite", err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
