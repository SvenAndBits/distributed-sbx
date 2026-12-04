package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// The picture an operator chose for a project.
//
// It is the only editable thing about a project. Everything else — the name,
// the description, whether it is private — is GitHub's, read and never written,
// and there is no "create project" anywhere. This exists because a list of a
// dozen repositories is scanned rather than read, and a picture is what makes
// scanning work.
//
// It lives in the hub's database because it has no node to live on: it is not
// terminal state, and no process has an opinion about
// it. Losing it costs a preference rather than work.

// maxIcon is the largest icon this hub keeps, as the length of the data URI.
//
// Half a megabyte is a very large icon and a very small image, which is the
// point: something bigger than this is a photograph somebody picked by mistake,
// and it would be drawn at 24 pixels. It has its own limit because the hub's
// general one is 64 KiB, sized for the small JSON objects every other endpoint
// takes.
const maxIcon = 512 << 10

// maxIconBody is the largest request body an icon endpoint reads: the icon
// itself plus room for the JSON object it arrives in.
//
// The two bounds are separate because they guard different things. maxIcon is
// what the hub keeps and what the screens promise; this one guards the read,
// and holding it to maxIcon exactly would refuse an icon of the documented size
// for the eleven bytes of {"icon":""} around it.
const maxIconBody = maxIcon + 1<<10

// iconTypes is what may be uploaded for a project. Three, because they are what
// a repository avatar or a logo actually is, and because every one of them
// renders in an <img> without the browser being asked to run anything.
var iconTypes = []string{"image/png", "image/jpeg", "image/svg+xml"}

// nodeIconTypes is what may be uploaded for a machine: an svg alone.
//
// A node's picture is chosen for a row that already carries the machine's name
// in a tooltip and a small badge elsewhere, and an operator making one is
// drawing a glyph, not uploading a photograph.
var nodeIconTypes = []string{"image/svg+xml"}

func (a *API) listProjectIcons(w http.ResponseWriter, r *http.Request) {
	icons, err := a.Store.ProjectIcons(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the project icons", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, icons)
}

// setProjectIcon takes a data URI and keeps it against a repository.
func (a *API) setProjectIcon(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}

	// Read against this endpoint's own bound rather than the hub's general one:
	// every other body here is a small JSON object, and 64 KiB is sized for
	// those.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIconBody))
	if err != nil {
		// Told apart, because a read can fail for a reason that is not the
		// size: a browser that goes away mid-upload is the ordinary one, and
		// answering that with "your image is too large" sends somebody to
		// shrink a file that was never the problem.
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
	if !readableIcon(icon, iconTypes) {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{
			Error: "an icon has to be a base64 data URI of a png, a jpeg or an svg",
		})

		return
	}

	stored, err := a.Store.SetProjectIcon(r.Context(), repo, icon)
	if err != nil {
		a.fail(w, r, "could not keep that icon", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, stored)
}

func (a *API) clearProjectIcon(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}

	if err := a.Store.ClearProjectIcon(r.Context(), repo); err != nil {
		a.fail(w, r, "could not unset that icon", err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// repoPath validates the hub-local project key, never a provider namespace.
func repoPath(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("projectId"), 10, 64)
	// Caller validation: project associations require positive database IDs.
	if err != nil || id <= 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "projectId must be a positive integer"})
		return 0, false
	}
	return id, true
}

// readableIcon is whether a string is a data URI this hub will keep: the data:
// scheme, one of types, base64, and base64 that actually decodes.
//
// The decode is the part worth doing. Everything else is a prefix anybody can
// write, and a stored icon that turns out not to be an image is a broken
// picture on a screen with no way to find out why. The scheme is checked all
// the same: every screen draws this string as an <img> source, and one without
// it is a relative URL — a broken picture and a pointless request back to the
// hub on every render.
func readableIcon(icon string, types []string) bool {
	if len(icon) > maxIcon {
		return false
	}

	head, payload, split := strings.Cut(icon, ",")
	if !split {
		return false
	}

	spec, scheme := strings.CutPrefix(head, "data:")
	if !scheme {
		return false
	}

	mime, encoding, split := strings.Cut(spec, ";")
	if !split || encoding != "base64" || payload == "" {
		return false
	}

	allowed := false
	for _, kind := range types {
		if mime == kind {
			allowed = true
		}
	}
	if !allowed {
		return false
	}

	_, err := base64.StdEncoding.DecodeString(payload)

	return err == nil
}
