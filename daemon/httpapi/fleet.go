package httpapi

import (
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
)

// topicFleetList obtains current hub-filtered public targets for a sandbox
// guest and publishes the matching OpenSSH files before returning entries. The
// topic comes from the Vault bearer alone, as on every guest Vault route; hub
// failure is never an empty success.
func (s *Server) topicFleetList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	listing, err := s.Node.TopicFleetList(r.Context(), vaultBearer(r))
	switch {
	case errors.Is(err, node.ErrVaultUnauthorized):
		s.vaultFailure(w, err)
	case err != nil:
		s.fail(w, http.StatusServiceUnavailable, err)
	default:
		s.respond(w, http.StatusOK, listing)
	}
}
