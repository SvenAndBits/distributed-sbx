package api

import (
	"context"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func (a *API) probeProjectCredential(ctx context.Context, g github, token string, project store.Project) (Capability, error) {
	if project.Provider == projectidentity.GitLab {
		client, err := gitlab.New(project.Instance, a.upstream())
		if err != nil {
			return Capability{}, fmt.Errorf("initialize GitLab credential probe: %w", err)
		}
		if err := client.ProbeRepository(ctx, token, project.Namespace); err != nil {
			return Capability{}, fmt.Errorf("probe GitLab repository credential: %w", err)
		}
		// Git read success proves no account identity, expiry, API or write scope.
		return Capability{Read: true, Valid: true}, nil
	}
	instance, err := a.githubInstance()
	if err != nil {
		return Capability{}, err
	}
	// Saved projects disconnected by changed service flags cannot use the new service.
	if project.Provider != projectidentity.GitHub || project.Instance != instance {
		return Capability{}, fmt.Errorf("project provider instance is disconnected")
	}
	return g.probeCredential(githubProjectContext(ctx, project.ProjectID), token, project.Namespace)
}
