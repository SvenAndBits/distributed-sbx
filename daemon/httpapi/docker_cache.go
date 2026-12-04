package httpapi

import (
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// endCheckoutRead releases a configuration read for an abandoned hub command.
func (s *Server) endCheckoutRead(w http.ResponseWriter, r *http.Request) {
	s.Node.EndCheckoutRead(r.PathValue("operationId"))
	w.WriteHeader(http.StatusNoContent)
}

// goldenCheck accepts project cache work without waiting for source refresh or
// a builder VM. Only the authenticated hub control mux exposes this route.
func (s *Server) goldenCheck(w http.ResponseWriter, r *http.Request) {
	var command protocol.GoldenCheck
	if !s.decodeWithin(w, r, &command, protocol.MaxSandboxCommandBytes) {
		return
	}
	if err := s.Node.CheckDockerCache(command); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
