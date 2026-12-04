package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// dockerCache returns the project's last reported cache state on each node,
// including disconnected nodes. Reading reports does not contact a node.
func (a *API) dockerCache(w http.ResponseWriter, r *http.Request) {
	projectID, ok := repoPath(w, r)
	if !ok {
		return
	}
	if _, err := a.Store.Project(r.Context(), projectID); err != nil {
		a.dockerCacheError(w, r, err)
		return
	}
	reports, err := a.Store.DockerCacheReports(r.Context(), projectID)
	if err != nil {
		a.fail(w, r, "could not read Docker cache reports", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, reports)
}

type dockerCacheActionRequest struct {
	ProjectID int64  `json:"projectId"`
	NodeID    string `json:"nodeId"`
}

// dockerCacheAction dispatches a forced rebuild or removal to one node. The
// node acknowledges acceptance; subsequent cache reports carry the outcome.
func (a *API) dockerCacheAction(w http.ResponseWriter, r *http.Request, action string) {
	var asked dockerCacheActionRequest
	if !read(w, r, &asked) {
		return
	}
	// Caller validation: cache actions require one project and one node.
	if asked.ProjectID <= 0 || strings.TrimSpace(asked.NodeID) == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "projectId and nodeId are required"})
		return
	}
	project, err := a.Store.Project(r.Context(), asked.ProjectID)
	if err != nil {
		a.dockerCacheError(w, r, err)
		return
	}
	node, ok := a.Nodes.Get(asked.NodeID)
	// Caller validation: dispatch requires a connected target, not a cached report.
	if !ok {
		auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: "node is not connected"})
		return
	}
	dir, err := a.Store.DockerCacheDir(r.Context(), asked.ProjectID, asked.NodeID)
	if err != nil {
		a.fail(w, r, "could not read Docker cache checkout directory", err)
		return
	}
	// A project with no remaining topics uses the node's canonical checkout path.
	// Existing topics retain their recorded path, including pre-move checkouts.
	if dir == "" {
		dir, err = (&projects.Checkout{Dir: node.Record.ProjectDir}).Path(project.Descriptor)
		if err != nil {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: err.Error()})
			return
		}
	}
	if err := a.sendGoldenCheck(r.Context(), node, asked.ProjectID, dir, action, protocol.GoldenImage{}); err != nil {
		a.fail(w, r, "could not dispatch Docker cache action", err)
		return
	}
	auth.WriteJSON(w, http.StatusAccepted, struct {
		Accepted bool `json:"accepted"`
	}{Accepted: true})
}

func (a *API) dockerCacheError(w http.ResponseWriter, r *http.Request, err error) {
	// Caller validation: missing projects are distinct from database failures.
	if errors.Is(err, sql.ErrNoRows) {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "project not found"})
		return
	}
	a.fail(w, r, "could not read Docker cache project", err)
}

// dispatchGoldenCheck refreshes inputs only for declared or retained caches.
// The stored-only gate precedes upstream lookups and survives last-topic deletion.
// Its failure never fails a topic; explicit operator actions use sendGoldenCheck.
func (a *API) dispatchGoldenCheck(ctx context.Context, node nodes.Connected, projectID int64, dir, action string, fallback protocol.GoldenImage) {
	if action == "check" { // Explicit force/remove actions do not depend on a current cache declaration.
		declared, err := a.Store.HasDockerCacheDeclaration(ctx, projectID, node.Record.ID)
		if err != nil {
			a.log().Warn("could not read project Docker cache declaration", "project", projectID, "node", node.Record.ID, "error", err)
			return
		}
		if !declared {
			return
		} // No cache declaration or retained disk permits an optional source refresh.
	}
	halt, going := a.beginDraining()
	if !going {
		return
	}
	go func() {
		defer a.drains.Done()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeTimeout)
		defer cancel()
		select {
		case <-halt:
			return
		default:
		}
		if err := a.sendGoldenCheck(ctx, node, projectID, dir, action, fallback); err != nil {
			a.log().Warn("could not check project Docker cache", "project", projectID, "node", node.Record.ID, "error", err)
		}
	}()
}

// sendGoldenCheck is shared by lifecycle hooks and the operator cache actions.
func (a *API) sendGoldenCheck(ctx context.Context, node nodes.Connected, projectID int64, dir, action string, fallback protocol.GoldenImage) error {
	project, err := a.Store.Project(ctx, projectID)
	if err != nil {
		return fmt.Errorf("read cache project: %w", err)
	}
	if action == "remove" { // Deletion needs local ownership only, even after an upstream removal or rename.
		command := protocol.GoldenCheck{Project: project.Descriptor, ProjectID: projectID, Dir: dir, Action: action}
		callCtx, cancel := context.WithTimeout(ctx, nodeTimeout)
		defer cancel()
		if err := a.sendJSON(callCtx, node, http.MethodPost, "/golden-check", command, nil); err != nil {
			return fmt.Errorf("remove Docker cache: %w", err)
		}
		return nil
	}
	source, err := a.repositorySource(ctx, projectID)
	if err != nil {
		return err
	}
	// Source discovery can fill a missing upstream ID.
	project, err = a.Store.Project(ctx, projectID)
	if err != nil {
		return fmt.Errorf("read refreshed cache project: %w", err)
	}
	hub, err := a.Store.ProjectConfig(ctx, projectID)
	if err != nil {
		return fmt.Errorf("read cache hub configuration: %w", err)
	}
	defaults, err := a.Store.SandboxStorageDefaults(ctx)
	if err != nil {
		return fmt.Errorf("read cache working capacity: %w", err)
	}
	image, err := a.Store.GoldenImage(ctx, projectID, node.Record.ID)
	if err != nil {
		return fmt.Errorf("read cache VM image: %w", err)
	}
	if image.Digest == "" {
		image = fallback
	} // Last-topic cleanup retained its immutable image before deleting the row.
	hosts, err := a.Store.GoldenGuestRegistries(ctx, projectID, node.Record.ID)
	if err != nil {
		return fmt.Errorf("read cache guest registries: %w", err)
	}
	command := protocol.GoldenCheck{Project: project.Descriptor, ProjectID: projectID, RepositorySource: source, Dir: dir, HubLayerYAML: []byte(hub.YAML), WorkingBytes: defaults.Capacities.WorkingBytes, GuestRegistries: hosts, Image: image, Action: action}
	callCtx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	if err := a.sendJSON(callCtx, node, http.MethodPost, "/golden-check", command, nil); err != nil {
		return fmt.Errorf("check Docker cache (%s): %w", action, err)
	}
	return nil
}

func (a *API) recordDockerCacheReport(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	var report protocol.DockerCacheReport
	if !read(w, r, &report) {
		return
	}
	// Caller validation: tunnel identity, not the supplied node field, owns a report.
	report.Node = nodeID
	if report.Project <= 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Docker cache report requires a project"})
		return
	}
	switch report.State {
	case "current", "stale", "building", "deferred", "failed":
	default:
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "invalid Docker cache state"})
		return
	}
	if _, err := a.Store.Project(r.Context(), report.Project); err != nil {
		// Caller validation: a deleted project is not a transient store failure.
		if errors.Is(err, sql.ErrNoRows) {
			auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "project not found"})
		} else {
			a.fail(w, r, "could not read Docker cache project", err)
		}
		return
	}
	if err := a.Store.PutDockerCacheReport(r.Context(), report); err != nil {
		a.fail(w, r, "could not store Docker cache report", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
