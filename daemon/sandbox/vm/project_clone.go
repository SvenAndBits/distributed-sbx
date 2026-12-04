package vm

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// ProjectCloneSecrets binds sandbox cloning to the lifecycle command's selected
// provider metadata. The host origin may use SSH; initial guest clones always use
// the validated public HTTPS endpoint and the separate project PAT.
func ProjectCloneSecrets(cfg *sandbox.Config, token string, service *sandbox.StaticService) (string, *CloneSecret, *ServiceSecret, error) {
	// Caller validation: an ad-hoc sandbox has no repository authority to bind.
	if cfg != nil && cfg.Project == (protocol.ProjectDescriptor{}) && cfg.RepositorySource == nil {
		return "", nil, nil, nil
	}
	// Caller validation: neither a host path nor an origin URL can supply missing
	// provider identity or authorize a different deployment's clone credential.
	if cfg == nil || cfg.RepositorySource == nil {
		return "", nil, nil, errors.New("sandbox clone requires the selected project and repository source")
	}
	if err := cfg.RepositorySource.ValidateProject(cfg.Project); err != nil {
		return "", nil, nil, fmt.Errorf("sandbox clone source: %w", err)
	}
	secret, err := NewCloneSecret(cfg.RepositorySource.HTTPSCloneURL, token)
	if err != nil {
		return "", nil, nil, err
	}
	var grant *ServiceSecret
	if service != nil {
		// Credential authority: the synthesized GitLab API grant belongs only
		// to the selected deployment hostname, never a catalog entry for another
		// provider. Existing GitHub service declarations are unchanged.
		if cfg.Project.Provider == "gitlab" {
			instance, _ := url.Parse(cfg.Project.Instance)
			if service.Env != "GITLAB_TOKEN" || len(service.Inject) != 1 || !strings.EqualFold(service.Inject[0].Domain, instance.Hostname()) || service.Inject[0].Scheme != "" {
				return "", nil, nil, errors.New("GitLab API grant must use the selected instance's synthesized gitlab service")
			}
		}
		grant = secret.ServiceSecret(*service)
	}
	return cfg.RepositorySource.HTTPSCloneURL, secret, grant, nil
}
