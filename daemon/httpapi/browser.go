package httpapi

import (
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// requestBrowser accepts one validated HTTP(S) URL from a sandbox guest and
// forwards it to hubd as the topic the Vault bearer belongs to. A 204
// acknowledges hubd's durable acceptance, not local queueing. Replaced
// preparations, unenrolled nodes and unavailable hubs fail visibly.
func (s *Server) requestBrowser(w http.ResponseWriter, r *http.Request) {
	var request protocol.BrowserRequest
	if !s.decode(w, r, &request) {
		return
	}
	err := s.Node.RequestBrowser(r.Context(), vaultBearer(r), request)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, node.ErrInvalid):
		s.fail(w, http.StatusBadRequest, err)
	case errors.Is(err, node.ErrVaultUnauthorized):
		s.vaultFailure(w, err)
	case errors.Is(err, node.ErrBrowserUnwired):
		s.fail(w, http.StatusServiceUnavailable, err)
	default:
		s.fail(w, http.StatusBadGateway, err)
	}
}
