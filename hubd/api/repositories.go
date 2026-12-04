package api

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type catalogConnection struct {
	Provider projectidentity.Provider
	Instance string
	ID       int64
	Revision int64
}

func (a *API) gitlabAccountClient(key catalogConnection) (*gitlab.Client, error) {
	client, err := gitlab.New(key.Instance, a.upstream())
	if err != nil {
		return nil, fmt.Errorf("initialize GitLab account client: %w", err)
	}
	return client.WithRateLimitObserver(func(failure *gitlab.APIError) { a.pauseCatalog(key, failure) }), nil
}

func (a *API) catalogPaused(key catalogConnection) bool {
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	return a.now().Before(a.catalogPauses[key])
}

func (a *API) pauseCatalog(key catalogConnection, err error) {
	var failure *gitlab.APIError
	var retry time.Duration
	var reset time.Time
	switch {
	case errors.As(err, &failure) && failure.RateLimited():
		retry, reset = failure.RetryAfter, failure.RateLimitReset
	default:
		return
	}
	now := a.now()
	until := now.Add(retry)
	if reset.After(now) && reset.After(until) {
		until = reset
	}
	// No usable provider reset: pause this connection for a fixed interval,
	// without sleeping or retrying inside the request handler.
	if !until.After(now) {
		until = now.Add(catalogRetryDefault)
	}
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	if a.catalogPauses == nil {
		a.catalogPauses = map[catalogConnection]time.Time{}
	}
	// Late responses cannot shorten a budget pause or erase another revision's
	// entry. A replacement revision starts with its own empty pause key.
	if until.After(a.catalogPauses[key]) {
		a.catalogPauses[key] = until
	}
}

// catalogRetryDefault is the pause after a rate limit that names no reset time.
const catalogRetryDefault = time.Minute

// CatalogRepository separates public project identity from GitHub's API shape.
type CatalogRepository struct {
	store.Project
	Description   string                     `json:"description"`
	DefaultBranch string                     `json:"defaultBranch"`
	ActivityAt    *string                    `json:"activityAt"`
	Private       bool                       `json:"private"`
	WebURL        string                     `json:"webUrl"`
	Source        *protocol.RepositorySource `json:"source"`
	metadata      *githubMetadataProof
}

type CatalogError struct {
	Provider     projectidentity.Provider `json:"provider"`
	Instance     string                   `json:"instance"`
	ConnectionID int64                    `json:"connectionId"`
	Name         string                   `json:"name"`
	Message      string                   `json:"message"`
	RateLimit    *GithubPause             `json:"rateLimit,omitempty"`
}

type Catalog struct {
	State        string              `json:"state"`
	Repositories []CatalogRepository `json:"repositories"`
	Errors       []CatalogError      `json:"errors"`
}

type APIProject struct {
	store.Project
	Saved bool `json:"saved"`
}

// listProjects serves retained identity independently from connection visibility.
// Discovery never deletes saved projects or substitutes a provider inferred from a name.
func (a *API) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := a.Store.Projects(r.Context())
	if err != nil {
		a.fail(w, r, "could not read saved projects", err)
		return
	}
	savedIDs, err := a.Store.SavedProjectIDs(r.Context())
	if err != nil {
		a.fail(w, r, "could not read saved project usage", err)
		return
	}
	saved := make(map[int64]bool, len(savedIDs))
	for _, id := range savedIDs {
		saved[id] = true
	}
	views := make([]APIProject, 0, len(projects))
	for _, project := range projects {
		views = append(views, APIProject{Project: project, Saved: saved[project.ProjectID]})
	}
	auth.WriteJSON(w, http.StatusOK, struct {
		Projects []APIProject `json:"projects"`
	}{Projects: views})
}

func (a *API) githubInstance() (string, error) {
	instance, err := projectidentity.CanonicalInstance(a.gitHub().webBase())
	if err != nil {
		return "", fmt.Errorf("read configured GitHub instance identity: %w", err)
	}
	return instance, nil
}

func activityAt(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func gitlabRepository(instance string, p gitlab.Project) (CatalogRepository, error) {
	d := projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: instance, Namespace: p.PathWithNamespace, UpstreamID: &p.ID}
	if err := d.Validate(); err != nil {
		return CatalogRepository{}, fmt.Errorf("validate GitLab catalog project: %w", err)
	}
	web, err := projectidentity.CanonicalInstance(p.WebURL)
	// Provider links must identify this exact deployment and namespace, not an
	// unrelated login page or a credential-bearing URL returned by an upstream.
	if err != nil || web != instance+"/"+p.PathWithNamespace {
		return CatalogRepository{}, errors.New("GitLab returned an invalid project web URL")
	}
	source := repositorySourceURLs(p.SSHURLToRepo, p.HTTPURLToRepo)
	if source != nil {
		if err := source.ValidateProject(d); err != nil {
			return CatalogRepository{}, fmt.Errorf("GitLab returned invalid repository source: %w", err)
		}
	}
	var activity *string
	if !p.LastActivityAt.IsZero() {
		activity = activityAt(p.LastActivityAt.UTC().Format(time.RFC3339Nano))
	}
	return CatalogRepository{Project: store.Project{Descriptor: d}, Description: p.Description, DefaultBranch: p.DefaultBranch, ActivityAt: activity, Private: p.Visibility != "public", WebURL: p.WebURL, Source: source}, nil
}

// listRepositories only merges complete connection catalogs. Upstream failures
// remain per-connection facts; database failures are server failures.
func (a *API) listRepositories(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ghLinks, err := a.Store.GithubLinks(ctx)
	if err != nil {
		a.fail(w, r, "could not read GitHub connections", err)
		return
	}
	glLinks, err := a.Store.GitlabLinks(ctx)
	if err != nil {
		a.fail(w, r, "could not read GitLab connections", err)
		return
	}
	ghCredentials, err := a.Store.GithubCredentials(ctx)
	if err != nil {
		a.fail(w, r, "could not read GitHub credentials", err)
		return
	}
	instance, err := a.githubInstance()
	if err != nil {
		a.fail(w, r, "invalid configured GitHub instance", err)
		return
	}
	result := Catalog{State: "no-connections", Repositories: []CatalogRepository{}, Errors: []CatalogError{}}
	byIdentity := map[string]CatalogRepository{}
	succeeded := 0
	scopes := map[string]bool{}
	addError := func(provider projectidentity.Provider, instance string, id int64, name string, err error) {
		entry := CatalogError{Provider: provider, Instance: instance, ConnectionID: id, Name: name, Message: err.Error()}
		var limit *githubRateLimit
		if errors.As(err, &limit) {
			entry.RateLimit = githubPauseFact(limit)
		}
		result.Errors = append(result.Errors, entry)
	}
	add := func(batch []CatalogRepository) {
		for _, repo := range batch {
			key := fmt.Sprintf("%s\x00%s\x00%d", repo.Provider, repo.Instance, *repo.UpstreamID)
			if _, exists := byIdentity[key]; !exists {
				byIdentity[key] = repo
			}
		}
	}
	for _, link := range ghLinks {
		if !link.Present {
			addError(projectidentity.GitHub, instance, link.ID, link.Name, errNoGithubCredentials)
		}
	}
	if err := a.syncGithubAccountScopes(ctx); err != nil {
		a.fail(w, r, "could not synchronize GitHub credential scopes", err)
		return
	}
	if err := a.syncGithubCatalogs(ctx); err != nil {
		a.fail(w, r, "could not synchronize GitHub catalogs", err)
		return
	}
	for _, credential := range ghCredentials {
		key := catalogConnection{projectidentity.GitHub, instance, credential.ID, credential.Revision}
		repositories, err := a.githubRepositories(ctx, githubAccountScope(key), credential.Token)
		if err != nil {
			addError(projectidentity.GitHub, instance, credential.ID, credential.Name, err)
			continue
		}
		batch := make([]CatalogRepository, 0, len(repositories))
		for _, repo := range repositories {
			d := projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: instance, Namespace: repo.FullName, UpstreamID: &repo.ID}
			if err = d.Validate(); err != nil {
				break
			}
			if repo.Source != nil {
				if err = repo.Source.ValidateProject(d); err != nil {
					break
				}
			}
			batch = append(batch, CatalogRepository{Project: store.Project{Descriptor: d}, Description: repo.Description, DefaultBranch: repo.DefaultBranch, ActivityAt: activityAt(repo.PushedAt), Private: repo.Private, WebURL: instance + "/" + repo.FullName, Source: repo.Source})
		}
		if err != nil {
			addError(projectidentity.GitHub, instance, credential.ID, credential.Name, err)
			continue
		}
		succeeded++
		scopes[string(projectidentity.GitHub)+"\x00"+instance] = true
		add(batch)
	}
	for _, link := range glLinks {
		if !link.Present {
			addError(projectidentity.GitLab, link.Instance, link.ID, link.Name, fmt.Errorf("GitLab credential is missing"))
		}
	}
	for _, link := range glLinks {
		if !link.Present {
			continue
		}
		key := catalogConnection{projectidentity.GitLab, link.Instance, link.ID, link.Revision}
		if a.catalogPaused(key) {
			addError(projectidentity.GitLab, link.Instance, link.ID, link.Name, errors.New("GitLab connection is paused after its rate limit"))
			continue
		}
		credential, err := a.Store.GitlabCredential(ctx, link.ID)
		if err != nil {
			a.fail(w, r, "could not read GitLab credential", err)
			return
		}
		client, err := a.gitlabAccountClient(key)
		var projects []gitlab.Project
		if err == nil {
			projects, err = client.Projects(ctx, credential.Token)
		}
		batch := make([]CatalogRepository, 0, len(projects))
		if err == nil {
			for _, project := range projects {
				var repo CatalogRepository
				repo, err = gitlabRepository(credential.Instance, project)
				if err != nil {
					break
				}
				batch = append(batch, repo)
			}
		}
		if err != nil {
			a.pauseCatalog(key, err)
			addError(projectidentity.GitLab, credential.Instance, credential.ID, credential.Name, err)
			continue
		}
		succeeded++
		scopes[string(projectidentity.GitLab)+"\x00"+credential.Instance] = true
		add(batch)
	}
	// Missing retained identities are checked before new catalog rows are
	// resolved, so a discovered rename cannot adopt its unresolved destination
	// or manufacture a second local row before the Move evidence is recorded.
	if err := a.refreshProjectMoves(ctx, scopes, byIdentity); err != nil {
		a.fail(w, r, "could not refresh project moves", err)
		return
	}
	for _, repo := range byIdentity {
		project, err := a.catalogProject(ctx, repo)
		if err != nil {
			a.fail(w, r, "could not resolve catalog project", err)
			return
		}
		repo.ProjectID = project.ProjectID
		result.Repositories = append(result.Repositories, repo)
	}
	sort.Slice(result.Repositories, func(i, j int) bool {
		x, y := result.Repositories[i], result.Repositories[j]
		if x.ActivityAt == nil && y.ActivityAt != nil {
			return false
		}
		if x.ActivityAt != nil && y.ActivityAt == nil {
			return true
		}
		if x.ActivityAt != nil && y.ActivityAt != nil {
			// Both provider adapters validate timestamps before accepting a complete catalog.
			xTime, _ := time.Parse(time.RFC3339Nano, *x.ActivityAt)
			yTime, _ := time.Parse(time.RFC3339Nano, *y.ActivityAt)
			if !xTime.Equal(yTime) {
				return xTime.After(yTime)
			}
		}
		if x.Instance != y.Instance {
			return x.Instance < y.Instance
		}
		if x.Namespace != y.Namespace {
			return x.Namespace < y.Namespace
		}
		if *x.UpstreamID != *y.UpstreamID {
			return *x.UpstreamID < *y.UpstreamID
		}
		return x.Provider < y.Provider
	})
	if len(ghLinks)+len(glLinks) > 0 {
		switch {
		case succeeded == 0:
			result.State = "failed"
		case len(result.Errors) > 0:
			result.State = "partial"
		default:
			result.State = "ready"
		}
	}
	auth.WriteJSON(w, http.StatusOK, result)
}
