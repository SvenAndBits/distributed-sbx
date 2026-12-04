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
	githubCatalogFreshness = 5 * time.Minute
	githubCatalogTimeout   = 2 * time.Minute
)

type githubCatalogEntry struct {
	repositories []Repository
	expires      time.Time
	bindings     map[int64]repositorySourceIdentity
}

type githubCatalogFlight struct {
	done         chan struct{}
	repositories []Repository
	err          error
	bindings     map[int64]repositorySourceIdentity
}

func githubCatalogBindings(instance string, repositories []Repository, projects []store.Project) map[int64]repositorySourceIdentity {
	bindings := make(map[int64]repositorySourceIdentity)
	for _, project := range projects {
		if project.Provider != projectidentity.GitHub || project.Instance != instance {
			continue
		}
		for _, repo := range repositories {
			if project.UpstreamID != nil && *project.UpstreamID == repo.ID || project.UpstreamID == nil && project.SameNamespace(repo.FullName) {
				binding := sourceIdentity(project)
				// Recording a newly verified ID does not change the namespace binding.
				binding.upstreamID = repo.ID
				bindings[project.ProjectID] = binding
				break
			}
		}
	}
	return bindings
}

func (entry *githubCatalogEntry) currentBindings(instance string, projects []store.Project) bool {
	current := githubCatalogBindings(instance, entry.repositories, projects)
	for id, previous := range entry.bindings {
		if current[id] != previous {
			return false
		}
	}
	for id, binding := range current {
		if _, held := entry.bindings[id]; held {
			continue
		}
		// Catalog resolution can create local rows after acquisition. Accept only
		// unchanged provider identities; a subsequently accepted Move invalidates
		// catalogs containing that identity, not other accounts' unrelated rows.
		for _, repo := range entry.repositories {
			if repo.ID == binding.upstreamID && !strings.EqualFold(repo.FullName, binding.namespace) {
				return false
			}
		}
	}
	entry.bindings = current
	return true
}

// Store authority is read under githubCatalogMu, so stale callers cannot prune
// newer revisions or publish a response detached by credential/binding changes.
func (a *API) pruneGithubCatalogs(ctx context.Context) ([]store.Project, error) {
	now := a.now()
	instance, err := a.githubInstance()
	if err != nil {
		return nil, err
	}
	links, err := a.Store.GithubLinks(ctx)
	if err != nil {
		return nil, fmt.Errorf("read GitHub catalog accounts: %w", err)
	}
	projects, err := a.Store.Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("read GitHub catalog bindings: %w", err)
	}
	current := make(map[credentialScope]bool, len(links))
	for _, link := range links {
		if link.Present {
			current[githubAccountScope(catalogConnection{Instance: instance, ID: link.ID, Revision: link.Revision})] = true
		}
	}
	for scope, entry := range a.githubCatalogEntries {
		// Only fresh, current complete catalogs can supply rows or metadata.
		if !current[scope] || !now.Before(entry.expires) || !entry.currentBindings(instance, projects) {
			delete(a.githubCatalogEntries, scope)
		}
	}
	for scope, flight := range a.githubCatalogFlights {
		// Pending catalogs do not yet identify which rows a concurrent binding
		// change affects. Fence them until the exact acquisition can be verified.
		if !current[scope] || !maps.Equal(flight.bindings, githubDeploymentBindings(scope.instance, projects)) {
			delete(a.githubCatalogFlights, scope)
		}
	}
	return projects, nil
}

func (a *API) syncGithubCatalogs(ctx context.Context) error {
	a.githubCatalogMu.Lock()
	defer a.githubCatalogMu.Unlock()
	_, err := a.pruneGithubCatalogs(ctx)
	return err
}

func (a *API) githubRepositories(ctx context.Context, scope credentialScope, token string) ([]Repository, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read GitHub catalog: %w", err)
	}
	a.githubCatalogMu.Lock()
	projects, err := a.pruneGithubCatalogs(ctx)
	if err != nil {
		a.githubCatalogMu.Unlock()
		return nil, err
	}
	if err := a.githubScoped(scope).currentScope(ctx); err != nil {
		a.githubCatalogMu.Unlock()
		return nil, err
	}
	if entry := a.githubCatalogEntries[scope]; entry != nil {
		repositories := copyGithubCatalog(entry.repositories)
		a.githubCatalogMu.Unlock()
		return repositories, nil
	}
	flight := a.githubCatalogFlights[scope]
	if flight == nil {
		flight = &githubCatalogFlight{done: make(chan struct{}), bindings: githubDeploymentBindings(scope.instance, projects)}
		if a.githubCatalogFlights == nil {
			a.githubCatalogFlights = make(map[credentialScope]*githubCatalogFlight)
		}
		a.githubCatalogFlights[scope] = flight
		// Each waiter can cancel independently; pagination has a bounded lifetime.
		go a.acquireGithubCatalog(context.WithoutCancel(ctx), scope, token, flight)
	}
	a.githubCatalogMu.Unlock()
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for GitHub catalog: %w", ctx.Err())
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read GitHub catalog: %w", err)
		}
		return copyGithubCatalog(flight.repositories), flight.err
	}
}

func (a *API) acquireGithubCatalog(ctx context.Context, scope credentialScope, token string, flight *githubCatalogFlight) {
	ctx, cancel := context.WithTimeout(ctx, githubCatalogTimeout)
	defer cancel()
	repositories, err := a.githubScoped(scope).repositories(ctx, token)
	if err == nil {
		for _, repo := range repositories {
			// Complete provider identities are required even for rows without clone URLs.
			if _, err = a.githubScoped(scope).projectDescriptor(repo.FullName, repo.ID); err != nil {
				break
			}
		}
	}
	a.githubCatalogMu.Lock()
	defer a.githubCatalogMu.Unlock()
	projects, pruneErr := a.pruneGithubCatalogs(ctx)
	if pruneErr != nil {
		err = pruneErr
	}
	if a.githubCatalogFlights[scope] != flight {
		err = errors.New("GitHub catalog credential or project binding changed during acquisition")
	} else {
		delete(a.githubCatalogFlights, scope)
		if err == nil {
			if a.githubCatalogEntries == nil {
				a.githubCatalogEntries = make(map[credentialScope]*githubCatalogEntry)
			}
			a.githubCatalogEntries[scope] = &githubCatalogEntry{repositories: copyGithubCatalog(repositories), expires: a.now().Add(githubCatalogFreshness), bindings: githubCatalogBindings(scope.instance, repositories, projects)}
		}
	}
	// Failed pagination never exposes an incomplete batch to any waiter.
	if err != nil {
		repositories = nil
	}
	flight.repositories, flight.err = repositories, err
	close(flight.done)
}

// Seed on demand after local project resolution, preserving the exact listing
// account and original expiry. Catalog reuse never initiates a metadata lookup.
func (a *API) githubCatalogMetadata(ctx context.Context, scope credentialScope, project store.Project) (githubMetadataEntry, bool, error) {
	// Project PAT permission sets cannot inherit an account's listing authority.
	if scope.kind != "account" || project.Provider != projectidentity.GitHub || project.Instance != scope.instance {
		return githubMetadataEntry{}, false, nil
	}
	a.githubCatalogMu.Lock()
	defer a.githubCatalogMu.Unlock()
	if _, err := a.pruneGithubCatalogs(ctx); err != nil {
		return githubMetadataEntry{}, false, err
	}
	entry := a.githubCatalogEntries[scope]
	if entry == nil {
		return githubMetadataEntry{}, false, nil
	}
	for _, repo := range entry.repositories {
		// All readers, including unknown-origin discovery, require provider-origin
		// web evidence here. Never substitute the catalog response's generated URL.
		if repo.Source == nil || !project.SameNamespace(repo.FullName) || project.UpstreamID != nil && *project.UpstreamID != repo.ID || !strings.EqualFold(repo.WebURL, scope.instance+"/"+repo.FullName) {
			continue
		}
		return githubMetadataEntry{repo: copyGithubMetadata(repo), expires: entry.expires}, true, nil
	}
	return githubMetadataEntry{}, false, nil
}

func copyGithubCatalog(repositories []Repository) []Repository {
	copy := make([]Repository, len(repositories))
	for i, repo := range repositories {
		copy[i] = copyGithubMetadata(repo)
	}
	return copy
}
