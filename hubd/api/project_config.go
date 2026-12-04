package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func (a *API) sandboxConfigSchema(w http.ResponseWriter, r *http.Request) {
	schema, err := sandbox.HubSchema()
	if err != nil {
		a.fail(w, r, "could not read sandbox schema", err)
		return
	}
	w.Header().Set("Content-Type", "application/schema+json")
	_, _ = w.Write(schema)
}

func (a *API) showProjectConfig(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}
	cfg, err := a.Store.ProjectConfig(r.Context(), repo)
	if err != nil {
		a.projectConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

type putProjectConfigRequest struct {
	YAML              string `json:"yaml"`
	Generation        *int64 `json:"generation"`
	Dockerfile        string `json:"dockerfile"`
	DockerfileEnabled bool   `json:"dockerfileEnabled"`
}

func (a *API) putProjectConfig(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}
	var body putProjectConfigRequest
	if !readLimit(w, r, &body, store.MaxProjectConfigBundleBytes) {
		return
	}
	if body.YAML == "" || body.Generation == nil || *body.Generation < 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "configuration and nonnegative generation are required"})
		return
	}
	bundle := store.ProjectConfig{YAML: body.YAML, Generation: *body.Generation, Dockerfile: body.Dockerfile, DockerfileEnabled: body.DockerfileEnabled}
	if err := store.ValidateProjectConfig(bundle); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	cfg, err := a.Store.PutProjectConfig(r.Context(), repo, bundle)
	if err != nil {
		a.projectConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

type deleteProjectConfigRequest struct {
	Generation *int64 `json:"generation"`
}

func (a *API) deleteProjectConfig(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}
	var body deleteProjectConfigRequest
	if !read(w, r, &body) {
		return
	}
	if body.Generation == nil || *body.Generation < 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "generation must be nonnegative"})
		return
	}
	cfg, err := a.Store.DeleteProjectConfig(r.Context(), repo, *body.Generation)
	if err != nil {
		a.projectConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

type appendProjectAllowRequest struct {
	Hosts []string `json:"hosts"`
}

func (a *API) appendProjectAllow(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoPath(w, r)
	if !ok {
		return
	}
	var body appendProjectAllowRequest
	if !read(w, r, &body) {
		return
	}
	if len(body.Hosts) == 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "hosts are required"})
		return
	}
	for _, host := range body.Hosts {
		if err := sandbox.Check([]byte("network:\n  allow: [" + strconv.Quote(host) + "]\n")); err != nil {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
			return
		}
	}
	cfg, err := a.Store.AppendProjectAllow(r.Context(), repo, body.Hosts)
	if err != nil {
		a.projectConfigError(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, cfg)
}

func (a *API) projectConfigError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrProjectNotFound), errors.Is(err, sql.ErrNoRows):
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "project not found"})
	case errors.Is(err, store.ErrProjectConfigConflict):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "project configuration changed; reload before saving"})
	case errors.Is(err, store.ErrInvalidProjectConfig):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	default:
		a.fail(w, r, "could not change project configuration", err)
	}
}
