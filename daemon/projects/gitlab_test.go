package projects_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func gitlabProject(namespace string) projectidentity.Descriptor {
	upstream := int64(17)
	return projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: "https://gitlab.example:8443/deployment", Namespace: namespace, UpstreamID: &upstream}
}

func gitlabSource(project projectidentity.Descriptor) *protocol.RepositorySource {
	return &protocol.RepositorySource{SSHCloneURL: "ssh://git@ssh.example:2222/" + project.Namespace + ".git", HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git"}
}

func TestGitLabPathIncludesInstanceFolderAndNamespace(t *testing.T) {
	c := &projects.Checkout{Dir: t.TempDir()}
	project := gitlabProject("Group/Subgroup/Api")
	got, err := c.Path(project)
	want := filepath.Join(c.Dir, "gitlab.example_8443_deployment", "Group", "Subgroup", "Api")
	if err != nil || got != want {
		t.Fatalf("path = %q, %v; want %q", got, err, want)
	}
	other := project
	other.Instance = "https://gitlab.example:8443/other"
	second, err := c.Path(other)
	if err != nil || second == got {
		t.Fatalf("different deployment shared a checkout: %q, %v", second, err)
	}
	for _, namespace := range []string{"group/../api", "group/-api", "group//api", "group/sub/../../api"} {
		project.Namespace = namespace
		if _, err := c.Path(project); !errors.Is(err, projects.ErrInvalid) {
			t.Fatalf("unsafe namespace %q: %v", namespace, err)
		}
	}
}

func TestGitLabExistingCheckoutAndHeldDirectory(t *testing.T) {
	c := &projects.Checkout{Dir: t.TempDir()}
	project := gitlabProject("group/sub/api")
	dir, err := c.Path(project)
	if err != nil {
		t.Fatal(err)
	}
	gitRepo(t, dir, project.Instance+"/"+project.Namespace+".git")
	bindGitLabFixture(t, project, dir)
	before := gitLabBindingOf(t, dir)
	got, cloned, err := c.Ensure(t.Context(), project, gitlabSource(project))
	if err != nil || cloned || got != dir {
		t.Fatalf("existing checkout = %q, %v, %v", got, cloned, err)
	}
	to := project
	to.Namespace = "group/renamed/api"
	source := protocol.RepositorySource{SSHCloneURL: "ssh://git@ssh.example:2222/" + to.Namespace + ".git", HTTPSCloneURL: to.Instance + "/" + to.Namespace + ".git"}
	if err := projects.ValidateGitLabBinding(t.Context(), dir, to); err != nil {
		t.Fatalf("namespace changed immutable binding: %v", err)
	}
	if _, _, err := c.EnsureAt(t.Context(), to, &source, dir); !errors.Is(err, projects.ErrInvalid) {
		t.Fatalf("binding bypassed old origin validation: %v", err)
	}
	result, err := c.Move(t.Context(), project, to, source)
	if err != nil || result.Outcome != protocol.ProjectMoveMoved {
		t.Fatalf("move = %+v, %v", result, err)
	}
	got, cloned, err = c.EnsureAt(t.Context(), to, &source, dir)
	if err != nil || cloned || got != dir {
		t.Fatalf("held checkout = %q, %v, %v", got, cloned, err)
	}
	latest := to
	latest.Namespace = "other/nested/final"
	latestSource := gitlabSource(latest)
	result, err = c.Move(t.Context(), to, latest, *latestSource, dir)
	if err != nil || result.Outcome != protocol.ProjectMoveMoved || origin(t, dir) != latestSource.HTTPSCloneURL {
		t.Fatalf("second Move lost the retained checkout: %+v, %v", result, err)
	}
	if after := gitLabBindingOf(t, dir); after != before {
		t.Fatalf("Move changed immutable identity: before=%s after=%s", before, after)
	}
	if got, cloned, err := c.EnsureAt(t.Context(), latest, latestSource, dir); err != nil || cloned || got != dir {
		t.Fatalf("second held-root reuse=%q,%v,%v", got, cloned, err)
	}
	missing := filepath.Join(c.Dir, "missing-held-root")
	if _, _, err := c.EnsureAt(t.Context(), to, &source, missing); !errors.Is(err, projects.ErrInvalid) {
		t.Fatalf("missing held directory: %v", err)
	}
}

const gitLabBindingKey = "distributed.projectIdentity"

func bindGitLabFixture(t *testing.T, project projectidentity.Descriptor, dir string) {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "config", "--local", gitLabBindingKey, gitLabFixtureBinding(t, project)).CombinedOutput(); err != nil {
		t.Fatalf("bind GitLab fixture: %v: %s", err, out)
	}
}

func gitLabFixtureBinding(t *testing.T, project projectidentity.Descriptor) string {
	t.Helper()
	binding, err := json.Marshal(struct {
		Provider   projectidentity.Provider `json:"provider"`
		Instance   string                   `json:"instance"`
		UpstreamID int64                    `json:"upstreamId"`
	}{project.Provider, project.Instance, *project.UpstreamID})
	if err != nil {
		t.Fatal(err)
	}
	return string(binding)
}

func gitLabBindingOf(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "config", "--local", "--get-all", gitLabBindingKey).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func TestGitLabNamespaceReuseRejectsDifferentCheckoutIdentity(t *testing.T) {
	t.Parallel()
	c := &projects.Checkout{Dir: t.TempDir()}
	a := gitlabProject("group/sub/api")
	dir, err := c.Path(a)
	if err != nil {
		t.Fatal(err)
	}
	source := gitlabSource(a)
	gitRepo(t, dir, source.HTTPSCloneURL)
	bindGitLabFixture(t, a, dir)
	const contents = "repository A files and config must remain unchanged\n"
	file := filepath.Join(dir, ".envrc")
	if err := os.WriteFile(file, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, ".git", "config")
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	b := a
	replacementID := int64(18)
	b.UpstreamID = &replacementID
	if path, err := c.Path(b); err != nil || path != dir {
		t.Fatalf("fixture does not share canonical path: %q %v", path, err)
	}
	if _, _, err := c.Ensure(t.Context(), b, source); !errors.Is(err, projects.ErrInvalid) || !strings.Contains(err.Error(), "conflicting project identity binding") {
		t.Fatalf("replacement adopted A checkout: %v", err)
	}
	if _, _, err := c.CheckedOut(t.Context(), b, source); !errors.Is(err, projects.ErrInvalid) {
		t.Fatalf("replacement config probe accepted A checkout: %v", err)
	}
	moved := b
	moved.Namespace = "other/replacement"
	if _, err := c.Move(t.Context(), b, moved, *gitlabSource(moved)); !errors.Is(err, projects.ErrInvalid) {
		t.Fatalf("replacement Move adopted A checkout: %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != contents {
		t.Fatalf("replacement changed A files: %q %v", got, err)
	}
	if after, err := os.ReadFile(configPath); err != nil || string(after) != string(before) {
		t.Fatalf("replacement changed A Git configuration: %q %v", after, err)
	}
	if got, cloned, err := c.Ensure(t.Context(), a, source); err != nil || cloned || got != dir {
		t.Fatalf("matching identity rejected: %q %v %v", got, cloned, err)
	}
	if got, there, err := c.CheckedOut(t.Context(), a, source); err != nil || !there || got != dir {
		t.Fatalf("matching identity probe rejected: %q %v %v", got, there, err)
	}
}

func TestGitLabExistingCheckoutRequiresLocalCompleteBinding(t *testing.T) {
	for _, kind := range []string{"unbound", "global only", "included only", "instance", "provider", "duplicate", "unknown upstream", "foreign origin"} {
		t.Run(kind, func(t *testing.T) {
			c := &projects.Checkout{Dir: t.TempDir()}
			project := gitlabProject("group/api")
			dir, err := c.Path(project)
			if err != nil {
				t.Fatal(err)
			}
			gitRepo(t, dir, gitlabSource(project).HTTPSCloneURL)
			binding := project
			switch kind {
			case "instance":
				binding.Instance = "https://gitlab.example:8443/another-root"
			case "provider":
				binding.Provider = projectidentity.GitHub
			case "foreign origin":
				if out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "remote", "set-url", "origin", "https://unrelated.example/group/api.git").CombinedOutput(); err != nil {
					t.Fatalf("change fixture origin: %v %s", err, out)
				}
			}
			switch kind {
			case "unbound":
			case "global only", "included only":
				config := filepath.Join(t.TempDir(), "identity.gitconfig")
				if out, err := exec.CommandContext(t.Context(), "git", "config", "--file", config, gitLabBindingKey, gitLabFixtureBinding(t, binding)).CombinedOutput(); err != nil {
					t.Fatalf("write external fixture config: %v %s", err, out)
				}
				if kind == "global only" {
					t.Setenv("GIT_CONFIG_GLOBAL", config)
				} else {
					if out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "config", "--local", "include.path", config).CombinedOutput(); err != nil {
						t.Fatalf("include fixture identity: %v %s", err, out)
					}
				}
			default:
				bindGitLabFixture(t, binding, dir)
			}
			if kind == "duplicate" {
				if out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "config", "--local", "--add", gitLabBindingKey, gitLabBindingOf(t, dir)).CombinedOutput(); err != nil {
					t.Fatalf("duplicate fixture binding: %v %s", err, out)
				}
			}
			if kind == "unknown upstream" {
				project.UpstreamID = nil
			}
			if _, _, err := c.Ensure(t.Context(), project, gitlabSource(project)); !errors.Is(err, projects.ErrInvalid) {
				t.Fatalf("%s checkout accepted: %v", kind, err)
			}
			if _, _, err := c.CheckedOut(t.Context(), project, gitlabSource(project)); !errors.Is(err, projects.ErrInvalid) {
				t.Fatalf("%s probe accepted: %v", kind, err)
			}
		})
	}
}

func TestGitLabRefusesUnmanagedDirectoriesAndSymlinkEscape(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(fmt.Sprint(symlink), func(t *testing.T) {
			c := &projects.Checkout{Dir: t.TempDir()}
			project := gitlabProject("group/sub/api")
			dir, err := c.Path(project)
			if err != nil {
				t.Fatal(err)
			}
			if symlink {
				if err := os.Symlink(t.TempDir(), filepath.Join(c.Dir, projectidentity.InstanceFolder(project.Instance))); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if _, _, err := c.Ensure(t.Context(), project, gitlabSource(project)); !errors.Is(err, projects.ErrInvalid) {
				t.Fatalf("conflicting path was accepted: %v", err)
			}
		})
	}
}

func TestGitLabMissingCLIReportsOptionalNodeSetup(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	c := &projects.Checkout{Dir: t.TempDir()}
	project := gitlabProject("group/api")
	if c.GitLabPossible() {
		t.Fatal("missing glab reported present")
	}
	if _, _, err := c.Ensure(t.Context(), project, gitlabSource(project)); !errors.Is(err, projects.ErrUnsupported) || !strings.Contains(err.Error(), "install glab 1.128.0") {
		t.Fatalf("missing optional CLI: %v", err)
	}
}
