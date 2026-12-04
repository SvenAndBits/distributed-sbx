package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
)

// MCPHandlerTimeout includes the five-minute approval window and tunnel overhead.
const MCPHandlerTimeout = 7 * time.Minute

func (s *Server) mcpRoutes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{"GET /mcp/tools": s.mcpTools, "POST /mcp/calls": s.mcpCall}
}

// mcpTools lists hub tools using only the guest's topic MCP bearer.
func (s *Server) mcpTools(w http.ResponseWriter, r *http.Request) {
	s.forwardMCP(w, r, "", nil)
}

// mcpCall forwards an opaque tool call.
func (s *Server) mcpCall(w http.ResponseWriter, r *http.Request) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&call); err != nil { // Caller validation: topic selectors and unknown fields are refused.
		s.fail(w, http.StatusBadRequest, errors.New("expected name and arguments"))
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF || call.Name == "" { // A call must name one tool in one JSON object.
		s.fail(w, http.StatusBadRequest, errors.New("expected one JSON object with a tool name"))
		return
	}
	s.forwardMCP(w, r, call.Name, call.Arguments)
}

func (s *Server) forwardMCP(w http.ResponseWriter, r *http.Request, name string, arguments json.RawMessage) {
	ctx, cancel := context.WithTimeout(r.Context(), MCPHandlerTimeout)
	defer cancel()
	w.Header().Set("Cache-Control", "no-store")
	result, err := s.Node.MCP(ctx, vaultBearer(r), name, arguments)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, node.ErrMCPUnauthorized) { // Caller validation is distinct from a hub transport failure.
			status = http.StatusUnauthorized
			w.Header().Set("WWW-Authenticate", `Bearer realm="distributed-mcp"`)
		}
		s.fail(w, status, err)
		return
	}
	s.respond(w, http.StatusOK, result)
}
