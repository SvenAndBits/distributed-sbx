package httpapi

import (
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// cleanupTopic does not acknowledge until the generation fence, active work,
// and every exact manifest category have reached a typed outcome.
func (s *Server) cleanupTopic(w http.ResponseWriter, r *http.Request) {
	var command protocol.CleanupCommand
	if !s.decode(w, r, &command) {
		return
	}
	ack, err := s.Node.CleanupTopic(r.Context(), command)
	if errors.Is(err, node.ErrStaleCleanup) {
		s.fail(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	s.respond(w, http.StatusOK, ack)
}
