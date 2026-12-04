package vm

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestProjectCloneSecretsUseSelectedHTTPSMetadata(t *testing.T) {
	project := protocol.ProjectDescriptor{Provider: "gitlab", Instance: "https://forge.example:8443/apps/gitlab", Namespace: "Group/Sub/Api"}
	source := &protocol.RepositorySource{SSHCloneURL: "ssh://git@separate-ssh.example:2222/Group/Sub/Api.git", HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git"}
	cfg := &sandbox.Config{Project: project, RepositorySource: source}
	url, secret, grant, err := ProjectCloneSecrets(cfg, "private-test-PAT", nil)
	if err != nil || url != source.HTTPSCloneURL || secret == nil || !secret.requireTLS || grant != nil {
		t.Fatalf("initial HTTPS clone authority: %q, %v, %v, %v", url, secret, grant, err)
	}
	_, _, grant, err = ProjectCloneSecrets(cfg, "private-test-PAT", &sandbox.StaticService{Env: "GITLAB_TOKEN", Inject: []sandbox.Inject{{Domain: "forge.example"}}})
	if err != nil || grant == nil || grant.placeholder != GuestGitLabTokenPlaceholder || grant.placeholder == secret.Placeholder() {
		t.Fatalf("separate explicit API authority: %v, %v", grant, err)
	}
	if _, _, _, err := ProjectCloneSecrets(cfg, "private-test-PAT", &sandbox.StaticService{Env: "GITHUB_TOKEN", Inject: []sandbox.Inject{{Domain: "github.com"}}}); err == nil {
		t.Fatal("a GitHub service grant accepted the GitLab project PAT")
	}
	cfg.Project.Instance = "https://forge.example:8443/other"
	if _, _, _, err := ProjectCloneSecrets(cfg, "private-test-PAT", nil); err == nil {
		t.Fatal("clone source authorized another deployment")
	}
	cfg.Project = project
	cfg.RepositorySource = nil
	if _, _, _, err := ProjectCloneSecrets(cfg, "private-test-PAT", nil); err == nil {
		t.Fatal("missing source metadata fell back to a host origin")
	}
}
