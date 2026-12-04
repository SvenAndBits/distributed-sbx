package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// GuestHandler serves the guest API: Vault, Fleet, browser and MCP, each behind
// the topic's own bearer. These routes are absent from the hub listener, and
// the hub routes are absent here: a guest that asks for a terminal or an
// inventory gets a 404 whatever credential it presents.
//
// The routes are tables rather than a run of registrations because they are a
// documented contract — `api.node.yaml` at the root of this repository — and
// TestTheSpecDescribesTheGuestAPI compares the two.
func (s *Server) GuestHandler() http.Handler {
	mux := http.NewServeMux()
	for pattern, handler := range s.vaultRoutes() {
		mux.HandleFunc(pattern, handler)
	}
	for pattern, handler := range s.mcpRoutes() {
		mux.HandleFunc(pattern, handler)
	}
	return mux
}

func (s *Server) vaultRoutes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /vault/profiles":        s.vaultProfiles,
		"POST /vault/token":          s.vaultToken,
		"POST /vault/registry-token": s.vaultRegistryToken,
		"POST /vault/terraform":      s.topicVaultTerraform,
		"GET /fleet":                 s.topicFleetList,
		"POST /browser":              s.requestBrowser,
	}
}

func vaultBearer(r *http.Request) string {
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok { // Caller must present the bearer authentication scheme.
		return ""
	}
	return bearer
}

// vaultProfiles discovers only the enabled, non-retired agent grants this
// topic is currently granted. The ephemeral bearer supplies topic identity; no request field does.
func (s *Server) vaultProfiles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	profiles, err := s.Node.VaultProfiles(r.Context(), vaultBearer(r))
	if err != nil {
		s.vaultFailure(w, err)
		return
	}
	s.respond(w, http.StatusOK, struct {
		Profiles []vault.Grant `json:"profiles"`
	}{profiles})
}

// vaultToken obtains one short-lived Google access token for a hub-resolved
// immutable agent grant. Cloud account/project/topic selectors are not accepted.
func (s *Server) vaultToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		GrantID string `json:"grantId"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		// Caller-controlled field names and values must not reach errors or logs.
		s.fail(w, http.StatusBadRequest, errors.New("expected a JSON object containing grantId"))
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		s.fail(w, http.StatusBadRequest, errors.New("expected one JSON object"))
		return
	}
	if req.GrantID == "" { // The caller must select a grant, never an implicit default.
		s.fail(w, http.StatusBadRequest, errors.New("grantId is required"))
		return
	}
	token, err := s.Node.VaultToken(r.Context(), vaultBearer(r), req.GrantID)
	if err != nil {
		s.vaultFailure(w, err)
		return
	}
	s.respond(w, http.StatusOK, token)
}

// vaultRegistryToken obtains one short-lived registry credential for a guest
// Docker pull. The caller names the registry authority Docker asked it about;
// the topic comes from the ephemeral bearer, as on every route here, and the
// cloud identity from the operator's approval. A host with no guest-approved
// mapping is a 403, which the credential helper turns into Docker's own "no
// credentials" answer rather than a failure.
func (s *Server) vaultRegistryToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Host string `json:"host"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		// Caller-controlled field names and values must not reach errors or logs.
		s.fail(w, http.StatusBadRequest, errors.New("expected a JSON object containing host"))
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		s.fail(w, http.StatusBadRequest, errors.New("expected one JSON object"))
		return
	}
	if req.Host == "" { // The caller must name a registry, never an implicit default.
		s.fail(w, http.StatusBadRequest, errors.New("host is required"))
		return
	}
	token, err := s.Node.VaultRegistryToken(r.Context(), vaultBearer(r), req.Host)
	if err != nil {
		s.vaultFailure(w, err)
		return
	}
	s.respond(w, http.StatusOK, token)
}

func (s *Server) vaultFailure(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, node.ErrVaultUnauthorized):
		status = http.StatusUnauthorized
		w.Header().Set("WWW-Authenticate", `Bearer realm="distributed-vault"`)
	case errors.Is(err, node.ErrVaultDenied):
		status = http.StatusForbidden
	}
	s.fail(w, status, err)
}
