package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func (a *API) refreshProjectMoves(ctx context.Context, scopes map[string]bool, listed map[string]CatalogRepository) error {
	projects, err := a.Store.Projects(ctx)
	if err != nil {
		return fmt.Errorf("read projects for Move refresh: %w", err)
	}
	savedIDs, err := a.Store.SavedProjectIDs(ctx)
	if err != nil {
		return fmt.Errorf("read retained projects for Move refresh: %w", err)
	}
	saved := make(map[int64]bool, len(savedIDs))
	for _, id := range savedIDs {
		saved[id] = true
	}
	for _, project := range projects {
		if !scopes[string(project.Provider)+"\x00"+project.Instance] {
			continue
		}
		// Completed catalog batches provide the evidence to settle listed identities.
		// Discovery-only rows do not justify individual metadata requests when
		// they disappear; only actual retained work needs a numeric Move lookup.
		if project.UpstreamID != nil {
			if _, found := listed[fmt.Sprintf("%s\x00%s\x00%d", project.Provider, project.Instance, *project.UpstreamID)]; found {
				continue
			}
		} else {
			matched := false
			for _, repo := range listed {
				if project.Provider == repo.Provider && project.Instance == repo.Instance && project.SameNamespace(repo.Namespace) {
					matched = true
					break
				}
			}
			if matched {
				continue
			}
		}
		if !saved[project.ProjectID] {
			continue
		}
		repo, err := a.projectRepository(ctx, project)
		if err != nil {
			var gl *gitlab.APIError
			if errors.Is(err, errGithubRepositoryMissing) || errors.Is(err, errRepositoryCredentialsMissing) || (errors.As(err, &gl) && (gl.NotFound() || gl.Denied())) {
				continue
			}
			a.log().Warn("could not refresh project Move metadata", "projectId", project.ProjectID, "error", err)
			continue
		}
		if err := a.settleProject(ctx, project, repo); err != nil {
			return err
		}
	}
	return nil
}

type ProjectMoveNodeView struct {
	NodeID  string `json:"nodeId"`
	Outcome string `json:"outcome"`
}

type ProjectMoveView struct {
	ID               int64                    `json:"id"`
	ProjectID        int64                    `json:"projectId"`
	Provider         projectidentity.Provider `json:"provider"`
	Instance         string                   `json:"instance"`
	From             string                   `json:"from"`
	To               string                   `json:"to"`
	UpstreamID       int64                    `json:"upstreamId"`
	TargetUpstreamID int64                    `json:"targetUpstreamId,omitempty"`
	HeldBy           int64                    `json:"heldBy,omitempty"`
	Refused          bool                     `json:"refused"`
	DetectedAt       string                   `json:"detectedAt"`
	MovedAt          string                   `json:"movedAt,omitempty"`
	Nodes            []ProjectMoveNodeView    `json:"nodes"`
}

type ProjectMovesResponse struct {
	Moves []ProjectMoveView `json:"moves"`
}

type MoveProjectResponse struct {
	ProjectMovesResponse
	ProjectID int64 `json:"projectId"`
}

func projectMoveViews(moves []store.ProjectMove) ProjectMovesResponse {
	result := ProjectMovesResponse{Moves: []ProjectMoveView{}}
	for _, m := range moves {
		view := ProjectMoveView{ID: m.ID, ProjectID: m.ProjectID, Provider: m.Provider, Instance: m.Instance, From: m.From, To: m.To, UpstreamID: m.UpstreamID, TargetUpstreamID: m.TargetUpstreamID, HeldBy: m.HeldBy, Refused: m.Refused(), DetectedAt: m.DetectedAt, MovedAt: m.MovedAt, Nodes: []ProjectMoveNodeView{}}
		for _, n := range m.Nodes {
			view.Nodes = append(view.Nodes, ProjectMoveNodeView{n.NodeID, n.Outcome})
		}
		result.Moves = append(result.Moves, view)
	}
	return result
}

func (a *API) settleProject(ctx context.Context, project store.Project, repo CatalogRepository) error {
	// Provider metadata is authoritative only within the saved scope and known upstream identity.
	if project.Provider != repo.Provider || project.Instance != repo.Instance || repo.UpstreamID == nil || (project.UpstreamID != nil && *project.UpstreamID != *repo.UpstreamID) {
		return store.ErrProjectIdentityConflict
	}
	if !project.SameNamespace(repo.Namespace) {
		if err := a.Store.RecordProjectMove(ctx, project.ProjectID, repo.Namespace, *repo.UpstreamID); err != nil {
			return fmt.Errorf("record project Move: %w", err)
		}
		return nil
	}
	if err := a.Store.ForgetFoundProjectMove(ctx, project.ProjectID); err != nil {
		return fmt.Errorf("clear unconfirmed project Move: %w", err)
	}
	if project.UpstreamID == nil {
		projects, err := a.Store.Projects(ctx)
		if err != nil {
			return fmt.Errorf("read projects holding upstream identity: %w", err)
		}
		for _, holder := range projects {
			// Verified identity already held under another name is Move evidence,
			// not permission to assign that ID to an unresolved destination row.
			if holder.ProjectID != project.ProjectID && holder.Provider == repo.Provider && holder.Instance == repo.Instance && holder.UpstreamID != nil && *holder.UpstreamID == *repo.UpstreamID {
				if err := a.Store.RecordProjectMove(ctx, holder.ProjectID, repo.Namespace, *repo.UpstreamID); err != nil {
					return fmt.Errorf("record upstream identity holder's Move: %w", err)
				}
				return nil
			}
		}
		if err := a.Store.RecordUpstreamID(ctx, project.ProjectID, *repo.UpstreamID); err != nil {
			return fmt.Errorf("record verified project upstream identity: %w", err)
		}
		return nil
	}
	return nil
}

// catalogProject associates verified scoped metadata without accepting a rename.
func (a *API) catalogProject(ctx context.Context, repo CatalogRepository) (store.Project, error) {
	projects, err := a.Store.Projects(ctx)
	if err != nil {
		return store.Project{}, fmt.Errorf("read projects for catalog identity: %w", err)
	}
	for _, project := range projects {
		if project.Provider != repo.Provider || project.Instance != repo.Instance {
			continue
		}
		if project.UpstreamID != nil && *project.UpstreamID == *repo.UpstreamID {
			if err := a.settleProject(ctx, project, repo); err != nil {
				return store.Project{}, err
			}
			return project, nil
		}
	}
	moves, err := a.Store.ProjectMoves(ctx)
	if err != nil {
		return store.Project{}, fmt.Errorf("read Moves for catalog identity: %w", err)
	}
	for _, move := range moves {
		// A verified rename can identify a namespace-only retained project
		// before its Move is accepted, including a refused occupied target.
		if move.Provider == repo.Provider && move.Instance == repo.Instance && move.UpstreamID == *repo.UpstreamID && repo.SameNamespace(move.To) {
			project, err := a.Store.Project(ctx, move.ProjectID)
			if err != nil {
				return project, fmt.Errorf("read moved catalog project: %w", err)
			}
			return project, nil
		}
	}
	namespaceMatches := 0
	for _, project := range projects {
		if project.Provider == repo.Provider && project.Instance == repo.Instance && project.SameNamespace(repo.Namespace) {
			namespaceMatches++
		}
	}
	for _, project := range projects {
		if project.Provider == repo.Provider && project.Instance == repo.Instance && project.SameNamespace(repo.Namespace) && project.UpstreamID == nil {
			// Namespace lookup cannot adopt one unresolved historical occupant
			// while another scoped identity retains the same display namespace.
			if namespaceMatches != 1 {
				return store.Project{}, store.ErrAmbiguousProjectIdentity
			}
			if err := a.settleProject(ctx, project, repo); err != nil {
				return store.Project{}, err
			}
			project.UpstreamID = repo.UpstreamID
			return project, nil
		}
	}
	project, err := a.Store.ResolveProject(ctx, repo.Descriptor)
	if err != nil {
		return project, fmt.Errorf("resolve catalog project identity: %w", err)
	}
	return project, nil
}

func (a *API) listProjectMoves(w http.ResponseWriter, r *http.Request) {
	moves, err := a.Store.ProjectMoves(r.Context())
	if err != nil {
		a.fail(w, r, "could not read project moves", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, projectMoveViews(moves))
}

func (a *API) recheckProjectMove(w http.ResponseWriter, r *http.Request) {
	id, ok := repoPath(w, r)
	if !ok {
		return
	}
	moves, err := a.Store.ProjectMoves(r.Context())
	if err != nil {
		a.fail(w, r, "could not read project moves", err)
		return
	}
	var selected *store.ProjectMove
	for i := range moves {
		if moves[i].ProjectID == id && moves[i].MovedAt == "" {
			selected = &moves[i]
			break
		}
	}
	if selected == nil {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no pending move of this project was found"})
		return
	}
	projects, err := a.Store.Projects(r.Context())
	if err != nil {
		a.fail(w, r, "could not read project identities", err)
		return
	}
	for _, project := range projects {
		if project.Provider != selected.Provider || project.Instance != selected.Instance {
			continue
		}
		if project.ProjectID != id && project.ProjectID != selected.HeldBy && !project.SameNamespace(selected.To) {
			continue
		}
		repo, err := a.projectRepository(r.Context(), project)
		if err != nil {
			var denied *gitlab.APIError
			// Missing visibility cannot withdraw verified Move evidence from
			// another connection or change the retained upstream identity.
			if errors.Is(err, errGithubRepositoryMissing) || (errors.As(err, &denied) && (denied.NotFound() || denied.Denied())) {
				continue
			}
			auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: err.Error()})
			return
		}
		if err := a.settleProject(r.Context(), project, repo); err != nil {
			a.fail(w, r, "could not record project metadata", err)
			return
		}
	}
	a.listProjectMoves(w, r)
}

func (a *API) moveProject(w http.ResponseWriter, r *http.Request) {
	id, ok := repoPath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	moves, err := a.Store.ProjectMoves(ctx)
	if err != nil {
		a.fail(w, r, "could not read project moves", err)
		return
	}
	var candidate *store.ProjectMove
	for i := range moves {
		if moves[i].ProjectID == id {
			candidate = &moves[i]
			if candidate.MovedAt == "" {
				break
			}
		}
	}
	if candidate == nil {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no move of this project was found"})
		return
	}
	source := candidate.Source
	if source == nil && !candidate.Refused() {
		project := store.Project{ProjectID: id, Descriptor: projectidentity.Descriptor{Provider: candidate.Provider, Instance: candidate.Instance, Namespace: candidate.To, UpstreamID: &candidate.UpstreamID}}
		repo, lookupErr := a.projectRepository(ctx, project)
		if lookupErr != nil {
			auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: lookupErr.Error()})
			return
		}
		// Move authority must still name the exact accepted target, not a later rename.
		if !project.SameNamespace(repo.Namespace) || repo.Source == nil {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "project Move metadata changed; check the move again"})
			return
		}
		source = repo.Source
	}
	enrolled, err := a.Store.ListNodes(ctx)
	if err != nil {
		a.fail(w, r, "could not read nodes", err)
		return
	}
	ids := make([]string, 0, len(enrolled))
	for _, node := range enrolled {
		ids = append(ids, node.ID)
	}
	move, err := a.Store.MoveProject(ctx, candidate.ID, ids, source)
	switch {
	case errors.Is(err, store.ErrUnknownProjectMove):
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: err.Error()})
		return
	case errors.Is(err, store.ErrProjectMoveRefused):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "project Move conflicts with another upstream identity"})
		return
	case err != nil:
		a.fail(w, r, "could not move project", err)
		return
	}
	a.recheckProjectCredential(ctx, move.ProjectID)
	group := sync.WaitGroup{}
	for _, part := range move.Nodes {
		if part.Outcome != "" && part.Outcome != store.MoveOriginKept {
			continue
		}
		node, connected := a.Nodes.Get(part.NodeID)
		if !connected {
			continue
		}
		group.Go(func() {
			if err := a.sendProjectMove(ctx, node, move); err != nil {
				a.log().Warn("node project Move is pending", "node", node.Record.ID, "projectId", move.ProjectID, "error", err)
			}
		})
	}
	group.Wait()
	remaining, err := a.Store.ProjectMoves(ctx)
	if err != nil {
		a.fail(w, r, "could not read remaining project moves", err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, MoveProjectResponse{ProjectMovesResponse: projectMoveViews(remaining), ProjectID: move.ProjectID})
}

func (a *API) sendProjectMove(ctx context.Context, node nodes.Connected, move store.ProjectMove) error {
	callCtx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	from := projectidentity.Descriptor{Provider: move.Provider, Instance: move.Instance, Namespace: move.From, UpstreamID: &move.UpstreamID}
	to := from
	to.Namespace = move.To
	source := move.Source
	if source == nil {
		repo, err := a.projectRepository(callCtx, store.Project{ProjectID: move.ProjectID, Descriptor: to})
		if err != nil {
			return err
		}
		if !to.SameNamespace(repo.Namespace) {
			return errors.New("accepted project Move source changed")
		}
		source = repo.Source
		if source != nil {
			source, err = a.Store.PinProjectMoveSource(callCtx, move.ID, *source)
			if err != nil {
				return fmt.Errorf("pin project Move source: %w", err)
			}
		}
	}
	// Origin writes require verified provider endpoints, including offline replay.
	if source == nil {
		return errors.New("moved project has no provider source metadata")
	}
	if err := source.ValidateProject(to); err != nil {
		return fmt.Errorf("validate project Move source: %w", err)
	}
	var result protocol.ProjectMoveResult
	topics, err := a.Store.Topics(callCtx)
	if err != nil {
		return fmt.Errorf("read topics for node project Move: %w", err)
	}
	dirs := []string{}
	for _, topic := range topics {
		if topic.ProjectID == move.ProjectID && topic.NodeID == node.Record.ID && topic.Dir != "" {
			dirs = append(dirs, topic.Dir)
		}
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	if err := a.sendJSON(callCtx, node, http.MethodPost, "/project-moves", protocol.ProjectMoveCommand{Dirs: dirs, FromProject: from, ToProject: to, Source: *source}, &result); err != nil {
		return fmt.Errorf("move project on node %s: %w", node.Record.ID, err)
	}
	switch result.Outcome {
	case protocol.ProjectMoveMoved, protocol.ProjectMoveAbsent, protocol.ProjectMoveKept:
	default:
		return fmt.Errorf("node returned invalid project Move outcome %q", result.Outcome)
	}
	if err := a.Store.RecordProjectMoveNode(ctx, move.ID, node.Record.ID, string(result.Outcome)); err != nil {
		return fmt.Errorf("record node project Move outcome: %w", err)
	}
	return nil
}

func (a *API) catchUpProjectMoves(ctx context.Context, node nodes.Connected) {
	owed, err := a.Store.OwedProjectMoves(ctx, node.Record.ID)
	if err != nil {
		a.log().Warn("could not read pending project moves", "node", node.Record.ID, "error", err)
		return
	}
	for _, move := range owed {
		// Caller authority: Stop or replacement ends catch-up before another delivery.
		if err := a.reconciliationCurrent(ctx, node); err != nil {
			return
		}
		if err := a.sendProjectMove(ctx, node, move); err != nil {
			a.log().Warn("node project Move remains pending", "node", node.Record.ID, "projectId", move.ProjectID, "error", err)
		}
	}
}

func (a *API) recheckProjectCredential(ctx context.Context, id int64) {
	project, err := a.Store.Project(ctx, id)
	if err != nil {
		a.log().Warn("could not read moved project", "projectId", id, "error", err)
		return
	}
	g := a.gitHub()
	var token string
	var present bool
	if project.Provider == projectidentity.GitHub {
		token, present, err = a.githubProjectCredential(ctx, id)
		g = a.githubScoped(githubProjectScope(project, token))
	} else {
		token, present, err = a.Store.ProjectCredentialToken(ctx, id)
	}
	if err != nil || !present {
		if err != nil {
			a.log().Warn("could not read moved project credential", "projectId", id, "error", err)
		}
		return
	}
	meta, _, err := a.Store.ProjectCredential(ctx, id)
	if err != nil {
		a.log().Warn("could not read moved project credential status", "projectId", id, "error", err)
		return
	}
	capability, err := a.probeProjectCredential(ctx, g, token, project)
	if err != nil {
		a.log().Warn("could not check moved project credential", "projectId", id, "error", err)
		return
	}
	meta.Login, meta.Kind, meta.Expiry = capability.Login, capability.Kind, capability.Expiry
	meta.Read, meta.Write, meta.PR, meta.Valid = capability.Read, capability.Write, capability.PR, capability.Valid
	if _, err := a.Store.SetProjectCredential(ctx, token, meta); err != nil {
		a.log().Warn("could not retain moved project credential status", "projectId", id, "error", err)
	}
}
