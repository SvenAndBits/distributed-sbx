package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func (a *API) showAdhocSandboxConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := a.Store.AdhocSandboxConfig(r.Context())
	if err != nil {
		a.adhocSandboxConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

type putAdhocSandboxConfigRequest struct {
	YAML       string `json:"yaml"`
	Generation *int64 `json:"generation"`
}

func (a *API) putAdhocSandboxConfig(w http.ResponseWriter, r *http.Request) {
	raw, ok := bodyLimit(w, r, store.MaxProjectConfigBundleBytes)
	if !ok {
		return
	}
	// Caller validation: the YAML-only layer must not silently discard a hub Dockerfile.
	var body putAdhocSandboxConfigRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !json.Valid(raw) {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "unreadable request"})
		return
	}
	if err := decoder.Decode(&body); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	// Caller validation: every write names the revision it replaces and supplies YAML.
	if body.YAML == "" || body.Generation == nil || *body.Generation < 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "configuration and nonnegative generation are required"})
		return
	}
	cfg, err := a.Store.PutAdhocSandboxConfig(r.Context(), store.AdhocSandboxConfig{YAML: body.YAML, Generation: *body.Generation})
	if err != nil {
		a.adhocSandboxConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

func (a *API) deleteAdhocSandboxConfig(w http.ResponseWriter, r *http.Request) {
	var body deleteProjectConfigRequest
	if !read(w, r, &body) {
		return
	}
	// Caller validation: deletion must name the revision it replaces.
	if body.Generation == nil || *body.Generation < 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "generation must be nonnegative"})
		return
	}
	cfg, err := a.Store.DeleteAdhocSandboxConfig(r.Context(), *body.Generation)
	if err != nil {
		a.adhocSandboxConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

func (a *API) appendAdhocSandboxAllow(w http.ResponseWriter, r *http.Request) {
	var body appendProjectAllowRequest
	if !read(w, r, &body) {
		return
	}
	// Caller validation: an allow update must name at least one host.
	if len(body.Hosts) == 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "hosts are required"})
		return
	}
	cfg, err := a.Store.AppendAdhocSandboxAllow(r.Context(), body.Hosts)
	if err != nil {
		a.adhocSandboxConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

func (a *API) adhocSandboxConfigError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrAdhocSandboxConfigConflict):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "ad-hoc sandbox configuration changed; reload before saving"})
	case errors.Is(err, store.ErrInvalidAdhocSandboxConfig):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	default:
		a.fail(w, r, "could not access ad-hoc sandbox configuration", err)
	}
}
