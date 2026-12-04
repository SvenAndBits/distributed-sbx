package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// What an operator calls a machine, and the picture beside it.
//
// Both belong to the hub rather than to the node: a machine reports its own
// hostname on every reconnection, so a name kept there would be erased, and a
// picture is a preference nothing on the machine has an opinion about. They are
// drawn where a machine is named — the Nodes screen and the sidebar — and a
// rename follows a node that is away, for the same reason a topic stays on the
// list when its machine is gone.

// maxDisplayName is how long an operator's name for a machine may be, in
// characters.
//
// It is a label on a row, not a sentence: this is what keeps a name from
// pushing a sidebar row and the card's own header sideways. The machine's own
// hostname is unbounded and read-only; this is the one an operator types.
const maxDisplayName = 64

type renameNodeRequest struct {
	DisplayName string `json:"displayName"`
}

// renameNode changes what the hub calls a machine. An empty name clears the
// operator's and falls back to the machine's own.
func (a *API) renameNode(w http.ResponseWriter, r *http.Request) {
	var asked renameNodeRequest
	if !read(w, r, &asked) {
		return
	}

	name := strings.TrimSpace(asked.DisplayName)
	if utf8.RuneCountInString(name) > maxDisplayName {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{
			Error: "a node name is at most 64 characters",
		})

		return
	}

	renamed, err := a.Store.RenameNode(r.Context(), r.PathValue("id"), name)
	if err != nil {
		a.fail(w, r, "could not rename that node", err)

		return
	}
	if !renamed {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such node"})

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (a *API) listNodeIcons(w http.ResponseWriter, r *http.Request) {
	icons, err := a.Store.NodeIcons(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the node icons", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, icons)
}

// setNodeIcon takes a data URI and keeps it against a machine.
func (a *API) setNodeIcon(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("nodeId")

	// Read against this endpoint's own bound rather than the hub's general one,
	// for the reason project icons do: every other body here is a small JSON
	// object, and this one is an image.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIconBody))
	if err != nil {
		// Told apart, because a read can fail for a reason that is not the
		// size: a browser that goes away mid-upload is the ordinary one.
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			auth.WriteJSON(w, http.StatusRequestEntityTooLarge, auth.Problem{
				Error: fmt.Sprintf("icon request exceeds the %d-byte limit", maxIconBody),
			})

			return
		}

		a.fail(w, r, "could not read that icon", err)

		return
	}

	var asked struct {
		Icon string `json:"icon"`
	}
	if err := json.Unmarshal(raw, &asked); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "unreadable request"})

		return
	}

	icon := strings.TrimSpace(asked.Icon)
	if !readableIcon(icon, nodeIconTypes) {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{
			Error: "an icon has to be a base64 data URI of an svg",
		})

		return
	}

	// The row it is written against is a foreign key, so a node that does not
	// exist is told apart here rather than surfacing as a constraint failure.
	node, err := a.Store.Node(r.Context(), id)
	if err != nil {
		a.fail(w, r, "could not read that node", err)

		return
	}
	if node == nil {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such node"})

		return
	}

	stored, err := a.Store.SetNodeIcon(r.Context(), id, icon)
	if err != nil {
		a.fail(w, r, "could not keep that icon", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, stored)
}

func (a *API) clearNodeIcon(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.ClearNodeIcon(r.Context(), r.PathValue("nodeId")); err != nil {
		a.fail(w, r, "could not unset that icon", err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
