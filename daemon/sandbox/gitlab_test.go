package sandbox_test

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestGitLabSelectedCatalogNeverReadsProjectPATFromSecretsSources(t *testing.T) {
	base, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	project := projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: "https://forge.example:8443/gitlab", Namespace: "group/sub/api"}
	selected, err := base.ForProject(project)
	if err != nil {
		t.Fatal(err)
	}
	service := selected.Services["gitlab"].Static
	if service == nil || service.Env != "GITLAB_TOKEN" || len(service.Inject) != 1 || service.Inject[0].Domain != "forge.example" {
		t.Fatalf("selected repository service = %+v", service)
	}
	if _, exists := base.Services["gitlab"]; exists {
		t.Fatal("selection mutated the shared catalog")
	}
	cfg, err := sandbox.Parse([]byte("secrets:\n  services: [gitlab]\n"), selected)
	if err != nil {
		t.Fatal(err)
	}
	if _, lookedUp := cfg.Secrets.Allow["GITLAB_TOKEN"]; lookedUp {
		t.Fatal("repository PAT was added to secrets.sources lookup")
	}
	if _, err := sandbox.Parse([]byte("secrets:\n  services: [gitlab]\n"), base); err == nil {
		t.Fatal("gitlab service accepted without a selected GitLab instance")
	}
	project.Provider, project.Instance, project.Namespace = projectidentity.GitHub, "https://github.com", "group/api"
	github, err := base.ForProject(project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.Parse([]byte("secrets:\n  services: [github]\n"), github); err != nil {
		t.Fatalf("existing GitHub declaration changed: %v", err)
	}
}
