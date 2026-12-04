package vm

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

func TestGitLabGuestCLIEnvironmentUsesSelectedDeploymentAndSeparatePlaceholder(t *testing.T) {
	cfg := &sandbox.Config{Project: projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: "https://forge.example:8443/apps/gitlab", Namespace: "group/sub/api"}}
	env, err := TopicGuestEnv("topic", cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"GITLAB_TOKEN": GuestGitLabTokenPlaceholder, "GITLAB_HOST": "forge.example:8443", "GITLAB_SUBFOLDER": "apps/gitlab", "GLAB_GIT_PROTOCOL": "https", "GLAB_SEND_TELEMETRY": "false"} {
		if env[key] != want {
			t.Fatalf("%s = %q, want %q", key, env[key], want)
		}
	}
	clone, err := NewCloneSecret(cfg.Project.Instance+"/"+cfg.Project.Namespace+".git", "real-private-project-PAT")
	if err != nil {
		t.Fatal(err)
	}
	if clone.Placeholder() == env["GITLAB_TOKEN"] {
		t.Fatal("automatic clone authority became API authority")
	}
	service := clone.ServiceSecret(sandbox.StaticService{Env: "GITLAB_TOKEN", Inject: []sandbox.Inject{{Domain: "forge.example"}}})
	if service.placeholder != env["GITLAB_TOKEN"] || !service.requireTLS {
		t.Fatal("explicit service grant does not bind the GitLab placeholder over TLS")
	}
	for _, value := range env {
		if strings.Contains(value, "real-private-project-PAT") {
			t.Fatal("real PAT reached the guest environment")
		}
	}
	cfg.Project = projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "group/api"}
	env, err = TopicGuestEnv("topic", cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GITLAB_TOKEN", "GITLAB_HOST", "GITLAB_SUBFOLDER", "GLAB_GIT_PROTOCOL"} {
		if _, exists := env[key]; exists {
			t.Fatalf("GitHub topic received %s", key)
		}
	}
}

func TestGitLabPinnedSSHFilesBindSelectedDeployment(t *testing.T) {
	project := protocol.ProjectDescriptor{Provider: "gitlab", Instance: "https://forge.example:8443/apps/gitlab", Namespace: "Group/Sub/Api"}
	source := protocol.RepositorySource{SSHCloneURL: "ssh://git@ssh.forge.example:2222/Group/Sub/Api.git", HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git"}
	endpoint, _, err := protocol.SSHRepositoryURL(source.SSHCloneURL)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := sshkeys.Snapshot{Project: &project, Source: &source, RepositoryEndpoint: &endpoint, KnownHosts: sshkeys.BundledKnownHosts(), Keys: []sshkeys.Key{}}
	if _, err := SSHFiles(snapshot); err != nil {
		t.Fatalf("GitLab deployment source was rejected by SSH provisioning: %v", err)
	}
	wrongRoot := project
	wrongRoot.Instance = "https://forge.example:8443/other"
	snapshot.Project = &wrongRoot
	if _, err := SSHFiles(snapshot); err == nil {
		t.Fatal("SSH provisioning accepted another deployment's project descriptor")
	}
}
