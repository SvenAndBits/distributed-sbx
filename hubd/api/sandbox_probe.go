package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type sandboxProbeRequest struct {
	ProjectID int64 `json:"projectId"`
	Clone     bool  `json:"clone"`
}

// sandboxProbe lets the node locate (or clone) the checkout, then the hub
// determines eligibility from the two configuration layers. The node's second
// pass checks only execution capabilities against the stamped document.
func (a *API) sandboxProbe(w http.ResponseWriter, r *http.Request) {
	var req sandboxProbeRequest
	if !read(w, r, &req) {
		return
	}
	// Preserve the project lookup's public error before resolving provider metadata.
	_, err := a.Store.Project(r.Context(), req.ProjectID)
	if err != nil {
		a.projectConfigError(w, r, err)
		return
	}
	project, source, err := a.projectSandboxSource(r.Context(), req.ProjectID)
	if err != nil {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: err.Error()})
		return
	}
	wire := struct {
		Project                protocol.ProjectDescriptor       `json:"project"`
		Source                 *protocol.RepositorySource       `json:"source"`
		Clone                  bool                             `json:"clone"`
		EffectiveSandboxConfig *protocol.EffectiveSandboxConfig `json:"effectiveSandboxConfig,omitempty"`
	}{Project: project.Descriptor, Source: source, Clone: req.Clone}
	node, connected := a.Nodes.Get(r.PathValue("id"))
	if !connected {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: "that node is not connected to this hub"})
		return
	}
	var first struct {
		Dir     string `json:"dir"`
		Capable bool   `json:"capable"`
		Failure *struct {
			Stage string `json:"stage"`
			Error string `json:"error"`
		} `json:"failure,omitempty"`
	}
	var firstAnswer json.RawMessage
	if err := a.sendJSON(r.Context(), node, http.MethodPost, "/sandbox-probes", wire, &firstAnswer); err != nil {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: fmt.Errorf("probe sandbox checkout: %w", err).Error()})
		return
	}
	if err := json.Unmarshal(firstAnswer, &first); err != nil {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: err.Error()})
		return
	}
	if first.Failure != nil {
		auth.WriteJSON(w, http.StatusOK, firstAnswer)
		return
	}
	if first.Dir == "" {
		auth.WriteJSON(w, http.StatusOK, firstAnswer)
		return
	}
	stamp, err := a.composeProjectSandbox(r.Context(), node, project, first.Dir, source)
	// With no declaration, the node's initial answer already describes eligibility.
	if errors.Is(err, errNoSandboxConfiguration) {
		auth.WriteJSON(w, http.StatusOK, firstAnswer)
		return
	}
	if err != nil {
		auth.WriteJSON(w, http.StatusOK, map[string]any{"failure": map[string]string{"stage": "config read or parse", "error": err.Error()}})
		return
	}
	var answer map[string]any
	wire.EffectiveSandboxConfig = stamp
	if err := a.sendJSON(r.Context(), node, http.MethodPost, "/sandbox-probes", wire, &answer); err != nil {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: fmt.Errorf("probe sandbox capabilities: %w", err).Error()})
		return
	}
	cfg, err := sandbox.Decode(stamp.YAML)
	if err != nil {
		a.fail(w, r, "could not read the composed sandbox image declaration", err)
		return
	}
	answer["customImage"] = cfg.HasCustomImage()
	auth.WriteJSON(w, http.StatusOK, answer)
}

func (a *API) projectSandboxSource(ctx context.Context, projectID int64) (store.Project, *protocol.RepositorySource, error) {
	source, err := a.repositorySource(ctx, projectID)
	if err != nil {
		return store.Project{}, nil, err
	}
	// Source discovery can verify the upstream identity. Use the refreshed descriptor.
	project, err := a.Store.Project(ctx, projectID)
	if err != nil {
		return store.Project{}, nil, fmt.Errorf("read project after resolving repository source: %w", err)
	}
	return project, source, nil
}

func (a *API) composeProjectSandbox(ctx context.Context, node nodes.Connected, project store.Project, dir string, source *protocol.RepositorySource) (*protocol.EffectiveSandboxConfig, error) {
	// Before a topic exists, the provider source (not the synthetic topic ID)
	// binds the checkout read to the project.
	topic := store.Topic{ID: "probe", NodeID: node.Record.ID, ProjectID: project.ProjectID, Repo: project.Namespace, Dir: dir}
	stamp, _, err := a.composeSourceConfigOnNode(ctx, topic, node, false, source, nil)
	return stamp, err
}
