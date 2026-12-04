package protocol_test

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestGitLabRepositorySourceBindsDeploymentAndExactNamespace(t *testing.T) {
	project := projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: "https://forge.example:8443/gitlab", Namespace: "Group/Sub/Api"}
	source := protocol.RepositorySource{SSHCloneURL: "ssh://git@ssh.forge.example:2222/Group/Sub/Api.git", HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git"}
	if err := source.ValidateProject(project); err != nil {
		t.Fatal(err)
	}
	for _, remote := range []string{source.SSHCloneURL, source.HTTPSCloneURL} {
		if !source.MatchesProjectRemote(project, remote) {
			t.Fatalf("approved remote did not match: %s", remote)
		}
	}
	for _, remote := range []string{
		"https://forge.example:8443/Group/Sub/Api.git",
		"https://forge.example:8443/other/Group/Sub/Api.git",
		"https://forge.example:8443/gitlab/group/Sub/Api.git",
		"https://forge.example/gitlab/Group/Sub/Api.git",
		"ssh://git@ssh.forge.example:2222/gitlab/Group/Sub/Api.git",
		"ssh://git@ssh.forge.example:2222/group/Sub/Api.git",
	} {
		if source.MatchesProjectRemote(project, remote) {
			t.Fatalf("foreign endpoint or namespace matched: %s", remote)
		}
	}
	wrong := source
	wrong.HTTPSCloneURL = "https://other.example:8443/gitlab/Group/Sub/Api.git"
	if err := wrong.ValidateProject(project); err == nil {
		t.Fatal("another HTTPS instance validated")
	}
}

func TestProjectSourceNormalizesDefaultHTTPSPortWithoutChangingAuthority(t *testing.T) {
	for _, project := range []protocol.ProjectDescriptor{
		{Provider: "gitlab", Instance: "https://forge.example", Namespace: "prefix/group/repo"},
		{Provider: "gitlab", Instance: "https://forge.example/prefix", Namespace: "group/repo"},
	} {
		source := protocol.RepositorySource{SSHCloneURL: "git@ssh.forge.example:" + project.Namespace + ".git", HTTPSCloneURL: "https://FORGE.example:443/prefix/group/repo.git"}
		if err := source.ValidateProject(project); err != nil {
			t.Fatalf("canonical instance rejected explicit default clone port: %v", err)
		}
		for _, remote := range []string{"https://forge.example/prefix/group/repo.git", source.HTTPSCloneURL} {
			if !source.MatchesProjectRemote(project, remote) {
				t.Fatalf("equivalent default HTTPS origin did not match: %s", remote)
			}
		}
		if source.MatchesProjectRemote(project, "https://forge.example:8443/prefix/group/repo.git") {
			t.Fatal("another HTTPS port matched the selected source")
		}
		source.HTTPSCloneURL = "https://forge.example:8443/prefix/group/repo.git"
		if err := source.ValidateProject(project); err == nil {
			t.Fatal("another HTTPS port validated against a default-port instance")
		}
	}
}

func TestRepositorySSHURLs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		url      string
		endpoint protocol.SSHEndpoint
	}{
		{"git@github.example:acme/api.git", protocol.SSHEndpoint{Host: "github.example", User: "git", Port: 22}},
		{"ssh://deploy@SSH.enterprise.example:2222/acme/api.git", protocol.SSHEndpoint{Host: "ssh.enterprise.example", User: "deploy", Port: 2222}},
		{"ssh://git@[2001:db8::1]:2222/acme/api.git", protocol.SSHEndpoint{Host: "2001:db8::1", User: "git", Port: 2222}},
		{"ssh://git@[2001:0db8::1]:2222/acme/api.git", protocol.SSHEndpoint{Host: "2001:0db8::1", User: "git", Port: 2222}},
		{"git@[2001:db8::1]:acme/api.git", protocol.SSHEndpoint{Host: "2001:db8::1", User: "git", Port: 22}},
	} {
		endpoint, repo, err := protocol.SSHRepositoryURL(tc.url)
		if err != nil || endpoint != tc.endpoint || repo != "acme/api" {
			t.Fatalf("parse %q = %+v %q %v", tc.url, endpoint, repo, err)
		}
	}
	for _, raw := range []string{
		"", "/local/repo", "file:///acme/api", "https://host/acme/api", "ext::malicious", "host:acme/api", "-git@host:acme/api",
		"git@-host:acme/api", "git@*.host:acme/api", "git@host:../api", "git@host:acme/../api", "git@host:acme/-api", "git@host:acme/api;malicious", "git@host:acme/$(malicious)",
		"ssh://git:password@host/acme/api", "ssh://git@host:0/acme/api", "ssh://git@host:/acme/api", "ssh://git@host:65536/acme/api", "ssh://git@host/acme/api?query", "ssh://git@host/acme/api#fragment", "ssh://git@host/acme/%61pi",
		"ssh://git%0aProxyCommand@host/acme/api", "git@host\nProxyCommand malicious:acme/api",
	} {
		if _, _, err := protocol.SSHRepositoryURL(raw); err == nil {
			t.Errorf("accepted unsafe source %q", raw)
		}
	}
}

func TestRepositorySourceChecksEndpointAndNamespace(t *testing.T) {
	t.Parallel()
	source := protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example:8443/acme/api.git"}
	project := protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example:8443", Namespace: "acme/api"}
	if err := source.ValidateProject(project); err != nil {
		t.Fatal(err)
	}
	other := project
	other.Namespace = "other/api"
	if err := source.ValidateProject(other); err == nil {
		t.Fatal("source identifies another namespace")
	}
	for _, remote := range []string{source.SSHCloneURL, source.HTTPSCloneURL, "ssh://deploy@SSH.enterprise.example:2222/ACME/API"} {
		if !source.MatchesProjectRemote(project, remote) {
			t.Errorf("refused existing approved origin %s", remote)
		}
	}
	for _, remote := range []string{
		"ssh://deploy@foreign.example:2222/acme/api.git", "ssh://deploy@ssh.enterprise.example:22/acme/api.git",
		"ssh://other@ssh.enterprise.example:2222/acme/api.git", "ssh://deploy@ssh.enterprise.example:2222/other/api.git",
		"https://foreign.example:8443/acme/api.git", "https://enterprise.example/acme/api.git", "https://token@enterprise.example:8443/acme/api.git",
	} {
		if source.MatchesProjectRemote(project, remote) {
			t.Errorf("accepted foreign origin %s", remote)
		}
	}
}
