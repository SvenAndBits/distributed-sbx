package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

const (
	githubMetadataFreshness = 5 * time.Minute
	githubMetadataTimeout   = 30 * time.Second
)

type githubMetadataKey struct {
	scope   credentialScope
	binding repositorySourceIdentity
}

type githubMetadataEntry struct {
	repo    Repository
	expires time.Time
}

// A successful read carries its original credential and expiry through source
// validation. Binding an initially unknown project must not invent a new TTL.
type githubMetadataProof struct {
	key         githubMetadataKey
	repo        Repository
	expires     time.Time
	pinEligible bool
}

func metadataRepository(key githubMetadataKey, entry githubMetadataEntry, pinEligible bool) Repository {
	repo := copyGithubMetadata(entry.repo)
	repo.metadata = &githubMetadataProof{key: key, repo: copyGithubMetadata(entry.repo), expires: entry.expires, pinEligible: pinEligible}
	return repo
}

type githubMetadataFlight struct {
	done     chan struct{}
	repo     Repository
	err      error
	bindings map[int64]repositorySourceIdentity
}

func (a *API) syncGithubMetadata(ctx context.Context) error {
	a.metadataMu.Lock()
	defer a.metadataMu.Unlock()
	_, err := a.pruneGithubMetadata(ctx)
	return err
}

// Prune while holding metadataMu, reading current store authority under that
// lock. A stale caller snapshot cannot erase a replacement's current entry.
func (a *API) pruneGithubMetadata(ctx context.Context) ([]store.Project, error) {
	instance, err := a.githubInstance()
	if err != nil {
		return nil, err
	}
	projects, err := a.Store.Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("read GitHub metadata bindings: %w", err)
	}
	bindings := make(map[int64]repositorySourceIdentity, len(projects))
	byID := make(map[int64]store.Project, len(projects))
	for _, project := range projects {
		bindings[project.ProjectID] = sourceIdentity(project)
		byID[project.ProjectID] = project
	}
	links, err := a.Store.GithubLinks(ctx)
	if err != nil {
		return nil, fmt.Errorf("read GitHub metadata accounts: %w", err)
	}
	scopes := make(map[credentialScope]bool, len(links))
	for _, link := range links {
		if link.Present {
			scopes[githubAccountScope(catalogConnection{Instance: instance, ID: link.ID, Revision: link.Revision})] = true
		}
	}
	projectIDs := make(map[int64]bool)
	for key := range a.githubMetadataEntries {
		if key.scope.kind == "project" {
			projectIDs[key.scope.id] = true
		}
	}
	for key := range a.githubMetadataFlights {
		if key.scope.kind == "project" {
			projectIDs[key.scope.id] = true
		}
	}
	for id := range projectIDs {
		project, found := byID[id]
		// Deleted project bindings cannot retain their token-digest keys.
		if !found {
			continue
		}
		token, present, err := a.Store.ProjectCredentialToken(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read GitHub metadata project credential: %w", err)
		}
		if present {
			scopes[githubProjectScope(project, token)] = true
		}
	}
	current := func(key githubMetadataKey) bool {
		return key.scope.instance == instance && scopes[key.scope] && (key.binding.projectID == 0 || bindings[key.binding.projectID] == key.binding)
	}
	for key, entry := range a.githubMetadataEntries {
		if !current(key) || !a.now().Before(entry.expires) {
			delete(a.githubMetadataEntries, key)
			continue
		}
		// Unbound discovery authority ends when the namespace or returned ID
		// acquires a stored binding. Follow the ID across accepted Moves: a new
		// occupant of the original namespace must receive a fresh provider lookup.
		if key.binding.projectID == 0 {
			for _, project := range projects {
				if project.Provider == key.binding.provider && project.Instance == key.binding.instance && (project.SameNamespace(key.binding.namespace) || project.UpstreamID != nil && *project.UpstreamID == entry.repo.ID) {
					delete(a.githubMetadataEntries, key)
					break
				}
			}
		}
	}
	for key, flight := range a.githubMetadataFlights {
		// Detaching obsolete flights fences their late publication, not waiters.
		// Unbound reads snapshot this deployment's bindings: a namespace can gain
		// a binding and Move away again before the pending response supplies its ID.
		if !current(key) || key.binding.projectID == 0 && !maps.Equal(flight.bindings, githubDeploymentBindings(key.binding.instance, projects)) {
			delete(a.githubMetadataFlights, key)
		}
	}
	return projects, nil
}

func githubDeploymentBindings(instance string, projects []store.Project) map[int64]repositorySourceIdentity {
	bindings := make(map[int64]repositorySourceIdentity)
	for _, project := range projects {
		if project.Provider == projectidentity.GitHub && project.Instance == instance {
			bindings[project.ProjectID] = sourceIdentity(project)
		}
	}
	return bindings
}

// githubRepositoryMetadata is opt-in read reuse. Move, reconnect and Check
// continue to use fresh client calls instead.
func (a *API) githubRepositoryMetadata(ctx context.Context, scope credentialScope, token string, project store.Project) (Repository, bool, error) {
	if err := ctx.Err(); err != nil {
		return Repository{}, false, fmt.Errorf("read GitHub repository metadata: %w", err)
	}
	key := githubMetadataKey{scope: scope, binding: sourceIdentity(project)}
	a.metadataMu.Lock()
	projects, err := a.pruneGithubMetadata(ctx)
	if err != nil {
		a.metadataMu.Unlock()
		return Repository{}, false, err
	}
	if err := a.githubScoped(scope).currentScope(ctx); err != nil {
		a.metadataMu.Unlock()
		return Repository{}, false, err
	}
	// Eligibility belongs to this reader, not to an earlier reader's shared
	// flight: joining an acquisition during a pause cannot create a new pin.
	eligible := !a.githubPaused(scope)
	if entry, ok := a.githubMetadataEntries[key]; ok && a.now().Before(entry.expires) {
		a.metadataMu.Unlock()
		return metadataRepository(key, entry, eligible), true, nil
	}
	flight := a.githubMetadataFlights[key]
	if flight == nil {
		seeded, found, err := a.githubCatalogMetadata(ctx, scope, project)
		if err != nil {
			a.metadataMu.Unlock()
			return Repository{}, false, err
		}
		if found {
			if a.githubMetadataEntries == nil {
				a.githubMetadataEntries = make(map[githubMetadataKey]githubMetadataEntry)
			}
			a.githubMetadataEntries[key] = seeded
			a.metadataMu.Unlock()
			return metadataRepository(key, seeded, eligible), true, nil
		}
		// A locally blocked read is not a failed refresh. It cannot consume
		// expired evidence or discard existing watch pins.
		if pause := a.githubPause(scope); pause != nil {
			a.metadataMu.Unlock()
			return Repository{}, false, pause
		}
		flight = &githubMetadataFlight{done: make(chan struct{})}
		if key.binding.projectID == 0 {
			flight.bindings = githubDeploymentBindings(key.binding.instance, projects)
		}
		if a.githubMetadataFlights == nil {
			a.githubMetadataFlights = make(map[githubMetadataKey]*githubMetadataFlight)
		}
		a.githubMetadataFlights[key] = flight
		// Acquisition has its own bounded lifetime: cancelling one reader cannot
		// cancel another reader sharing the same credential and binding.
		go a.acquireGithubMetadata(context.WithoutCancel(ctx), key, token, project, flight)
	}
	a.metadataMu.Unlock()
	select {
	case <-ctx.Done():
		return Repository{}, false, fmt.Errorf("wait for GitHub repository metadata: %w", ctx.Err())
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return Repository{}, false, fmt.Errorf("read GitHub repository metadata: %w", err)
		}
		repo := copyGithubMetadata(flight.repo)
		if repo.metadata != nil {
			proof := *repo.metadata
			proof.pinEligible = proof.pinEligible && eligible
			repo.metadata = &proof
		}
		return repo, flight.err == nil, flight.err
	}
}

func (a *API) acquireGithubMetadata(ctx context.Context, key githubMetadataKey, token string, project store.Project, flight *githubMetadataFlight) {
	ctx, cancel := context.WithTimeout(ctx, githubMetadataTimeout)
	defer cancel()
	client := a.githubScoped(key.scope)
	var repo Repository
	var found bool
	var err error
	if project.UpstreamID == nil {
		repo, found, err = client.repository(ctx, token, project.Namespace)
	} else {
		repo, found, err = client.repositoryByID(ctx, token, *project.UpstreamID)
	}
	if err == nil && !found {
		err = errGithubRepositoryMissing
	}
	valid := err == nil && repo.ID > 0 && project.SameNamespace(repo.FullName) && (project.UpstreamID == nil || *project.UpstreamID == repo.ID) && repo.Source != nil && (repo.WebURL == "" || strings.EqualFold(repo.WebURL, project.Instance+"/"+repo.FullName))
	if valid {
		d := project.Descriptor
		d.Namespace, d.UpstreamID = repo.FullName, &repo.ID
		err = repo.Source.ValidateProject(d)
		valid = err == nil
	}
	a.metadataMu.Lock()
	defer a.metadataMu.Unlock()
	projects, pruneErr := a.pruneGithubMetadata(ctx)
	if pruneErr != nil {
		err = pruneErr
	}
	if key.binding.projectID == 0 && err == nil {
		for _, known := range projects {
			// A fresh unbound response still cannot return an identity already
			// held under another namespace, including a completed accepted Move.
			if known.Provider == project.Provider && known.Instance == project.Instance && known.UpstreamID != nil && *known.UpstreamID == repo.ID && !known.SameNamespace(repo.FullName) {
				err = fmt.Errorf("%w: repository upstream identity is bound to another namespace", store.ErrProjectIdentityConflict)
				break
			}
		}
	}
	// Only the still-current acquisition may publish. A detached late response
	// must neither recreate authority nor replace a newer flight's result.
	if a.githubMetadataFlights[key] != flight {
		err = errors.New("GitHub repository binding or credential changed during acquisition")
	} else {
		delete(a.githubMetadataFlights, key)
		// A completed refresh failure or invalid provider identity ends retained
		// authority; a later pause must not conceal the failed verification.
		delete(a.githubMetadataEntries, key)
		if valid && err == nil {
			if a.githubMetadataEntries == nil {
				a.githubMetadataEntries = make(map[githubMetadataKey]githubMetadataEntry)
			}
			entry := githubMetadataEntry{repo: copyGithubMetadata(repo), expires: a.now().Add(githubMetadataFreshness)}
			a.githubMetadataEntries[key] = entry
			repo = metadataRepository(key, entry, true)
		}
	}
	flight.repo, flight.err = repo, err
	close(flight.done)
}

func copyGithubMetadata(repo Repository) Repository {
	if repo.Source != nil {
		source := *repo.Source
		repo.Source = &source
	}
	return repo
}
