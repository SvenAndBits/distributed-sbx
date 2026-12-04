package api

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

// topicClaudeDesktop is the answer to GET /api/topics/{topicId}/claude-desktop.
type topicClaudeDesktop struct {
	// Enabled opens the destinations Claude Desktop's own Claude Code reaches
	// at the topic's next boot.
	Enabled bool `json:"enabled"`
	// RestartPending is whether the switch differs from the one the topic's
	// last successful boot applied.
	RestartPending bool `json:"restartPending"`
}

// setTopicClaudeDesktopRequest is the body of PUT
// /api/topics/{topicId}/claude-desktop.
type setTopicClaudeDesktopRequest struct {
	Enabled *bool `json:"enabled"`
}

func (a *API) showTopicClaudeDesktop(w http.ResponseWriter, r *http.Request) {
	topicID := r.PathValue("topicId")
	enabled, err := a.Store.TopicClaudeDesktop(r.Context(), topicID)
	if err != nil {
		a.claudeDesktopFailure(w, r, err)
		return
	}
	pending, err := a.Store.ClaudeDesktopRestartPending(r.Context(), topicID)
	if err != nil {
		a.claudeDesktopFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, topicClaudeDesktop{Enabled: enabled, RestartPending: pending})
}

// setTopicClaudeDesktop saves the switch. A running sandbox applies it at its
// next restart; the GET answer and the topic's denials answer report the
// restart as owed until then.
func (a *API) setTopicClaudeDesktop(w http.ResponseWriter, r *http.Request) {
	var req setTopicClaudeDesktopRequest
	if !readKnownFields(w, r, &req) {
		return
	}
	// Caller validation: omission must not silently close or open destinations.
	if req.Enabled == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "enabled must be a boolean"})
		return
	}
	if err := a.Store.SetTopicClaudeDesktop(r.Context(), r.PathValue("topicId"), *req.Enabled); err != nil {
		a.claudeDesktopFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) claudeDesktopFailure(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})
		return
	}
	a.fail(w, r, "could not access the topic's Claude Desktop switch", err)
}
