package httpapi

import (
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// moveProject is the hub's half of a repository GitHub moved reaching this
// machine: this node's checkout of it is pointed at the new name, if it has
// one and its origin names the old. Asked again it answers the same way, so
// the hub can resend a part it never heard the answer to.
//
// A node with no project directory has no checkouts, so it has nothing to
// move.
func (s *Server) moveProject(w http.ResponseWriter, r *http.Request) {
	var command protocol.ProjectMoveCommand
	if !s.decode(w, r, &command) {
		return
	}
	if s.Projects == nil {
		s.respond(w, http.StatusOK, protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent})
		return
	}

	result, err := s.Projects.Move(r.Context(), command.FromProject, command.ToProject, command.Source, command.Dirs...)
	if err != nil {
		s.failFrom(w, err)
		return
	}
	s.respond(w, http.StatusOK, result)
}
