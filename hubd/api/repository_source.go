package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

var (
	errRepositorySource             = errors.New("repository source")
	errRepositoryCredentialsMissing = errors.New("repository metadata credentials are unavailable")
)

func (a *API) topicRepositorySource(ctx context.Context, topic store.Topic, refresh bool) (*protocol.RepositorySource, error) {
	if topic.ProjectID == 0 {
		return nil, nil
	}
	project, err := a.Store.Project(ctx, topic.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRepositorySource, err)
	}
	retained, err := a.Store.TopicRepositorySource(ctx, topic.ID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRepositorySource, err)
	}
	if retained != nil {
		// Retained source authority belongs to this exact project, including its deployment path.
		if err := retained.ValidateProject(project.Descriptor); err != nil {
			return nil, fmt.Errorf("%w: retained source does not match project; complete the accepted Move", errRepositorySource)
		}
		if !refresh {
			return retained, nil
		}
	}
	source, err := a.repositorySource(ctx, topic.ProjectID)
	if err != nil {
		// A read_repository-only clone PAT cannot refresh metadata. The previously
		// verified public source remains valid after metadata access is removed.
		if retained != nil && errors.Is(err, errRepositoryCredentialsMissing) {
			return retained, nil
		}
		return nil, fmt.Errorf("%w: %w", errRepositorySource, err)
	}
	return source, nil
}

// projectRepository never dispatches a saved identity to another instance's
// credentials. Account tokens and the per-project clone PAT remain independent.
func (a *API) projectRepository(ctx context.Context, project store.Project) (CatalogRepository, error) {
	return a.projectRepositoryMetadata(ctx, project, nil, false)
}

func (a *API) projectRepositoryMetadata(ctx context.Context, project store.Project, continuation func() error, reuse bool) (CatalogRepository, error) {
	if reuse && project.Provider == projectidentity.GitHub {
		if err := a.syncGithubMetadata(ctx); err != nil {
			return CatalogRepository{}, err
		}
	}
	if project.Provider == projectidentity.GitLab {
		links, err := a.Store.GitlabLinks(ctx)
		if err != nil {
			return CatalogRepository{}, fmt.Errorf("read GitLab metadata connections: %w", err)
		}
		var last error
		for _, link := range links {
			// Caller authority: replaced reconnects cannot try another credential.
			if continuation != nil {
				if err := continuation(); err != nil {
					return CatalogRepository{}, err
				}
			}
			if link.Instance != project.Instance || !link.Present {
				continue
			}
			key := catalogConnection{projectidentity.GitLab, link.Instance, link.ID, link.Revision}
			// Upstream rate limits cover catalog and per-project metadata reads
			// alike. Only this credential revision is paused; other accounts remain usable.
			if a.catalogPaused(key) {
				continue
			}
			credential, err := a.Store.GitlabCredential(ctx, link.ID)
			if err != nil {
				return CatalogRepository{}, fmt.Errorf("read GitLab metadata credential: %w", err)
			}
			client, err := a.gitlabAccountClient(key)
			if err != nil {
				return CatalogRepository{}, fmt.Errorf("initialize GitLab metadata client: %w", err)
			}
			var upstream gitlab.Project
			if project.UpstreamID != nil {
				upstream, err = client.Project(ctx, credential.Token, *project.UpstreamID)
			} else {
				upstream, err = client.ProjectByNamespace(ctx, credential.Token, project.Namespace)
			}
			if err != nil {
				a.pauseCatalog(key, err)
				last = err
				continue
			}
			return gitlabRepository(project.Instance, upstream)
		}
		if last != nil {
			// Account API visibility does not authorize substituting another instance's PAT.
			last = fmt.Errorf("%w: %w", errRepositoryCredentialsMissing, last)
		}
		token, present, err := a.Store.ProjectCredentialToken(ctx, project.ProjectID)
		if err != nil {
			return CatalogRepository{}, fmt.Errorf("read GitLab project credential: %w", err)
		}
		if present {
			// Caller authority: project PAT fallback belongs to the active reconnect.
			if continuation != nil {
				if err := continuation(); err != nil {
					return CatalogRepository{}, err
				}
			}
			client, err := gitlab.New(project.Instance, a.upstream())
			if err != nil {
				return CatalogRepository{}, fmt.Errorf("initialize GitLab project credential client: %w", err)
			}
			var upstream gitlab.Project
			if project.UpstreamID != nil {
				upstream, err = client.Project(ctx, token, *project.UpstreamID)
			} else {
				upstream, err = client.ProjectByNamespace(ctx, token, project.Namespace)
			}
			if err == nil {
				return gitlabRepository(project.Instance, upstream)
			}
			last = fmt.Errorf("%w: %w", errRepositoryCredentialsMissing, err)
		}
		if last != nil {
			return CatalogRepository{}, last
		}
		return CatalogRepository{}, errRepositoryCredentialsMissing
	}
	instance, err := a.githubInstance()
	if err != nil {
		return CatalogRepository{}, err
	}
	// A service flag change disconnects retained projects; it does not rebind them.
	if project.Provider != projectidentity.GitHub || project.Instance != instance {
		return CatalogRepository{}, errRepositoryCredentialsMissing
	}
	credentials, err := a.Store.GithubCredentials(ctx)
	if err != nil {
		return CatalogRepository{}, fmt.Errorf("read GitHub metadata credentials: %w", err)
	}
	token, present, err := a.githubProjectCredential(ctx, project.ProjectID)
	if err != nil {
		return CatalogRepository{}, fmt.Errorf("read GitHub project credential: %w", err)
	}
	if present {
		credentials = append(credentials, store.GithubCredential{GithubLink: store.GithubLink{Name: "Project credential"}, Token: token})
	}
	if len(credentials) == 0 {
		return CatalogRepository{}, errRepositoryCredentialsMissing
	}
	last := errRepositoryCredentialsMissing
	var failure error
	for _, credential := range credentials {
		// Caller authority: replaced reconnects cannot try another credential.
		if continuation != nil {
			if err := continuation(); err != nil {
				return CatalogRepository{}, err
			}
		}
		key := catalogConnection{projectidentity.GitHub, instance, credential.ID, credential.Revision}
		scope := githubAccountScope(key)
		if credential.ID == 0 {
			scope = githubProjectScope(project, credential.Token)
		}
		if !reuse && a.githubPaused(scope) {
			failure = &githubRateLimit{Resource: githubCore}
			continue
		}
		var repo Repository
		var found bool
		var err error
		switch {
		case reuse:
			repo, found, err = a.githubRepositoryMetadata(ctx, scope, credential.Token, project)
		case project.UpstreamID != nil:
			repo, found, err = a.githubScoped(scope).repositoryByID(ctx, credential.Token, *project.UpstreamID)
		default:
			repo, found, err = a.githubScoped(scope).repository(ctx, credential.Token, project.Namespace)
		}
		if err == nil && !found {
			err = errGithubRepositoryMissing
		}
		if err == nil {
			d := projectidentity.Descriptor{Provider: project.Provider, Instance: project.Instance, Namespace: repo.FullName, UpstreamID: &repo.ID}
			return CatalogRepository{Project: store.Project{ProjectID: project.ProjectID, Descriptor: d}, Source: repo.Source, WebURL: instance + "/" + repo.FullName, metadata: repo.metadata}, nil
		}
		last = fmt.Errorf("%s: %w", credential.Name, err)
		// Inaccessible metadata must not become a definitive absence merely
		// because another account cannot see this project.
		if !errors.Is(err, errGithubRepositoryMissing) {
			failure = last
		}
	}
	if failure != nil {
		return CatalogRepository{}, failure
	}
	return CatalogRepository{}, last
}

func (a *API) repositorySource(ctx context.Context, projectID int64) (*protocol.RepositorySource, error) {
	result, err := a.discoverRepositorySource(ctx, projectID, nil)
	return result.source, err
}

// Values, not pointer addresses, identify a retained provider binding.
type repositorySourceIdentity struct {
	projectID  int64
	provider   projectidentity.Provider
	instance   string
	namespace  string
	upstreamID int64
}

func sourceIdentity(project store.Project) repositorySourceIdentity {
	identity := repositorySourceIdentity{projectID: project.ProjectID, provider: project.Provider, instance: project.Instance, namespace: project.Namespace}
	if project.UpstreamID != nil {
		identity.upstreamID = *project.UpstreamID
	}
	return identity
}

type repositoryDiscovery struct {
	identity   repositorySourceIdentity
	responseID int64
	source     *protocol.RepositorySource
	metadata   *githubMetadataProof
}

func (a *API) discoverRepositorySource(ctx context.Context, projectID int64, continuation func() error) (result repositoryDiscovery, err error) {
	return a.discoverRepositorySourceMetadata(ctx, projectID, continuation, false)
}

func (a *API) discoverRepositorySourceMetadata(ctx context.Context, projectID int64, continuation func() error, reuse bool) (result repositoryDiscovery, err error) {
	if projectID == 0 {
		return result, nil
	}
	project, err := a.Store.Project(ctx, projectID)
	if err != nil {
		return result, fmt.Errorf("read repository source project: %w", err)
	}
	result.identity = sourceIdentity(project)
	repo, err := a.projectRepositoryMetadata(ctx, project, continuation, reuse)
	if err != nil {
		// A namespace-only GitHub project can still use node-local gh checkout
		// without hub metadata credentials, as before. Known upstream projects
		// and changed service instances must retain their provider binding.
		if errors.Is(err, errRepositoryCredentialsMissing) && project.Provider == projectidentity.GitHub && project.UpstreamID == nil {
			instance, instanceErr := a.githubInstance()
			if instanceErr != nil {
				return result, instanceErr
			}
			if project.Instance == instance {
				return result, nil
			}
		}
		return result, err
	}
	// Provider-returned identities cannot rebind a saved project or silently accept a rename.
	if project.UpstreamID != nil && *repo.UpstreamID != *project.UpstreamID {
		return result, errors.New("repository upstream identity changed")
	}
	if !project.SameNamespace(repo.Namespace) {
		if err := a.settleProject(ctx, project, repo); err != nil {
			return result, err
		}
		return result, fmt.Errorf("project %s was renamed to %s; accept Move before preparing it", project.Namespace, repo.Namespace)
	}
	if repo.Source == nil {
		return result, errors.New("provider returned no clone URLs")
	}
	if err := repo.Source.ValidateProject(repo.Descriptor); err != nil {
		return result, fmt.Errorf("provider returned invalid clone URLs: %w", err)
	}
	if project.UpstreamID == nil {
		if err := a.Store.RecordUpstreamID(ctx, projectID, *repo.UpstreamID); err != nil {
			return result, fmt.Errorf("record repository source upstream identity: %w", err)
		}
	}
	result.source, result.responseID = repo.Source, *repo.UpstreamID
	result.metadata = repo.metadata
	return result, nil
}
