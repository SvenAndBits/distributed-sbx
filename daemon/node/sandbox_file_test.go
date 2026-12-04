package node_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestSandboxFileRejectsReusedGitlabNamespaceBeforeReadingConfig(t *testing.T) {
	checkout, _ := gitSandboxCheckout(t, "# configuration from the original project\n")
	const instance = "https://forge.example/gitlab"
	const namespace = "acme/subgroup/widgets"
	source := &protocol.RepositorySource{
		SSHCloneURL:   "ssh://git@ssh.example/acme/subgroup/widgets.git",
		HTTPSCloneURL: instance + "/" + namespace + ".git",
	}
	runGit(t, checkout, "remote", "set-url", "origin", source.HTTPSCloneURL)
	id := int64(101)
	project := protocol.ProjectDescriptor{Provider: "gitlab", Instance: instance, Namespace: namespace, UpstreamID: &id}
	n := nodeWith(t, node.Config{})
	if _, err := n.SandboxFile(t.Context(), "first", checkout, project, source); err == nil {
		t.Fatal("read configuration from an unbound existing checkout")
	}
	marker, err := json.Marshal(struct {
		Provider   string `json:"provider"`
		Instance   string `json:"instance"`
		UpstreamID int64  `json:"upstreamId"`
	}{"gitlab", instance, id})
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, checkout, "config", "--local", "distributed.projectIdentity", string(marker))
	file, err := n.SandboxFile(t.Context(), "first", checkout, project, source)
	if err != nil || !file.Present || string(file.Bytes) != "# configuration from the original project\n" {
		t.Fatalf("original project's file = %+v, %v", file, err)
	}
	replacementID := int64(202)
	project.UpstreamID = &replacementID
	if _, err := n.SandboxFile(t.Context(), "replacement", checkout, project, source); err == nil {
		t.Fatal("read old configuration for a replacement repository with the same origin URL")
	}
	got, err := exec.CommandContext(t.Context(), "git", "-C", checkout, "config", "--local", "--get", "distributed.projectIdentity").Output()
	if err != nil || strings.TrimSpace(string(got)) != string(marker) {
		t.Fatalf("refused file request changed the original identity binding: %q, %v", got, err)
	}
}

func TestSandboxFileReturnsRawBytesAndFencesCheckout(t *testing.T) {
	n := nodeWith(t, node.Config{})
	fake := newRecordingSandbox()
	n.UseSandbox(fake, catalog(t), tokenFor("clone"), registryFor("registry"))
	checkout, _ := gitSandboxCheckout(t, "network:\n  allow: [example.com]\n")
	runGit(t, checkout, "remote", "set-url", "origin", "git@github.com:acme/widgets.git")
	prepareSandboxLifecycle(t, n, "topic", checkout)
	raw := []byte("not: [valid yaml\n")
	file := filepath.Join(checkout, ".distributed", "sandbox.yaml")
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := n.SandboxFile(t.Context(), "topic", checkout, testProject("acme/widgets"), nil)
	if err != nil || !got.Present || string(got.Bytes) != string(raw) || !got.LocallyModified || got.HeadCommit == "" {
		t.Fatalf("sandbox file = %+v, err=%v", got, err)
	}
	if _, err := n.SandboxFile(t.Context(), "topic", t.TempDir(), testProject("acme/widgets"), nil); err == nil {
		t.Fatal("a different checkout was readable through this topic")
	}
	if _, err := n.SandboxFile(t.Context(), "unknown", checkout, testProject(""), nil); err == nil {
		t.Fatal("a first file request without a repository was accepted")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	missing, err := n.SandboxFile(t.Context(), "topic", checkout, testProject("acme/widgets"), nil)
	if err != nil || missing.Present || missing.HeadCommit == "" {
		t.Fatalf("missing config: %+v, err=%v", missing, err)
	}
}

func TestProvenanceUsesHubStampAfterCheckoutFileChanges(t *testing.T) {
	reports := make(chan protocol.TopicProvenance, 1)
	n := nodeWith(t, node.Config{AnnounceProvenance: func(p protocol.TopicProvenance) { reports <- p }})
	fake := newRecordingSandbox()
	n.UseSandbox(fake, catalog(t), tokenFor("clone"), registryFor("registry"))
	checkout, _ := gitSandboxCheckout(t, "# original config\n")
	want := testSandboxStamp(t, checkout).RuntimeConfigHash
	prepareSandboxLifecycle(t, n, "topic", checkout)
	if got := <-reports; got.RuntimeConfigHash != want || got.HostCommit == "" {
		t.Fatalf("provenance = %+v", got)
	}
}

func TestFirstSandboxFileRequestIsFencedToRepositoryPath(t *testing.T) {
	n := nodeWith(t, node.Config{})
	checkout, _ := gitSandboxCheckout(t, "# raw project bytes\n")
	runGit(t, checkout, "remote", "set-url", "origin", "git@github.com:acme/widgets.git")
	n.UseProjects(&projects.Checkout{Dir: filepath.Dir(filepath.Dir(filepath.Dir(checkout)))})
	file, err := n.SandboxFile(t.Context(), "new-topic", checkout, testProject("acme/widgets"), nil)
	if err != nil || !file.Present || string(file.Bytes) != "# raw project bytes\n" {
		t.Fatalf("first file request = %+v, err=%v", file, err)
	}
	if _, err := n.SandboxFile(t.Context(), "new-topic", checkout, testProject("acme/another"), nil); err == nil {
		t.Fatal("a first file request read another repository's directory")
	}
}

func TestSandboxFileAcceptsUnbornCheckout(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "github.com", "acme", "widgets")
	if out, err := exec.CommandContext(t.Context(), "git", "init", "--quiet", checkout).CombinedOutput(); err != nil {
		t.Fatalf("init checkout: %v: %s", err, out)
	}
	runGit(t, checkout, "remote", "add", "origin", "https://github.com/acme/widgets.git")
	n := nodeWith(t, node.Config{})
	n.UseProjects(&projects.Checkout{Dir: root})
	file, err := n.SandboxFile(t.Context(), "new-topic", checkout, testProject("acme/widgets"), nil)
	if err != nil || file.Present || file.HeadCommit != "" || file.LocallyModified {
		t.Fatalf("unborn checkout file = %+v, err=%v", file, err)
	}
}

func TestSandboxFileRejectsAnotherOwnerWithTheSameCheckoutBasename(t *testing.T) {
	checkout, _ := gitSandboxCheckout(t, "# bob's config\n")
	root := filepath.Dir(filepath.Dir(filepath.Dir(checkout)))
	bob := filepath.Join(root, "github.com", "bob", "widgets")
	if err := os.MkdirAll(filepath.Dir(bob), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(checkout, bob); err != nil {
		t.Fatal(err)
	}
	checkout = bob
	runGit(t, checkout, "remote", "set-url", "origin", "https://github.com/bob/widgets.git")
	n := nodeWith(t, node.Config{})
	n.UseProjects(&projects.Checkout{Dir: root})

	if _, err := n.SandboxFile(t.Context(), "first", checkout, testProject("alice/widgets"), nil); err == nil {
		t.Fatal("first pull returned bob's config for alice/widgets")
	}
	file, err := n.SandboxFile(t.Context(), "first", checkout, testProject("bob/widgets"), nil)
	if err != nil || !file.Present || string(file.Bytes) != "# bob's config\n" {
		t.Fatalf("bob's first pull = %+v, err=%v", file, err)
	}

	n.UseSandbox(newRecordingSandbox(), catalog(t), tokenFor("clone"), registryFor("registry"))
	prepareSandboxLifecycle(t, n, "existing", checkout)
	if _, err := n.SandboxFile(t.Context(), "existing", checkout, testProject("alice/widgets"), nil); err == nil {
		t.Fatal("prepared topic returned bob's config for alice/widgets")
	}
	if _, err := n.SandboxFile(t.Context(), "existing", checkout, testProject(""), nil); err == nil {
		t.Fatal("prepared topic returned config without a repository binding")
	}
}

func TestSandboxFileRejectsCheckoutWithoutOrigin(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "github.com", "alice", "widgets")
	runGit(t, root, "init", checkout)
	n := nodeWith(t, node.Config{})
	n.UseProjects(&projects.Checkout{Dir: root})
	if _, err := n.SandboxFile(t.Context(), "first", checkout, testProject("alice/widgets"), nil); err == nil {
		t.Fatal("originless checkout was attributed to alice/widgets")
	}
}

func TestSandboxFileRejectsDirectoryWithoutGitEvenWhenConfigIsAbsent(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "github.com", "acme", "widgets")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	n := nodeWith(t, node.Config{})
	n.UseProjects(&projects.Checkout{Dir: root})
	if _, err := n.SandboxFile(t.Context(), "new-topic", checkout, testProject("acme/widgets"), nil); err == nil {
		t.Fatal("directory without git reported a checkout HEAD")
	}
}

func TestSandboxFileChecksTheProviderEndpointBeforeReadingConfiguration(t *testing.T) {
	checkout, _ := gitSandboxCheckout(t, "# endpoint-bound config\n")
	n := nodeWith(t, node.Config{})
	n.UseProjects(&projects.Checkout{Dir: filepath.Dir(filepath.Dir(filepath.Dir(checkout)))})
	source := &protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/acme/widgets.git", HTTPSCloneURL: "https://enterprise.example/acme/widgets.git"}
	for _, remote := range []string{
		"ssh://deploy@foreign.example:2222/acme/widgets.git",
		"ssh://deploy@ssh.enterprise.example:22/acme/widgets.git",
		"https://foreign.example/acme/widgets.git",
	} {
		runGit(t, checkout, "remote", "set-url", "origin", remote)
		if _, err := n.SandboxFile(t.Context(), "first", checkout, testProject("acme/widgets", "https://enterprise.example"), source); err == nil {
			t.Fatalf("read configuration from foreign endpoint %s", remote)
		}
	}
	for _, remote := range []string{source.SSHCloneURL, source.HTTPSCloneURL} {
		runGit(t, checkout, "remote", "set-url", "origin", remote)
		file, err := n.SandboxFile(t.Context(), "first", checkout, testProject("acme/widgets", "https://enterprise.example"), source)
		if err != nil || !file.Present || string(file.Bytes) != "# endpoint-bound config\n" {
			t.Fatalf("refused existing approved origin %s: %+v %v", remote, file, err)
		}
	}
	runGit(t, checkout, "remote", "set-url", "origin", source.SSHCloneURL)
	runGit(t, checkout, "config", "url.ssh://deploy@foreign.example:2222/acme/widgets.git.insteadOf", source.SSHCloneURL)
	if _, err := n.SandboxFile(t.Context(), "first", checkout, testProject("acme/widgets", "https://enterprise.example"), source); err == nil {
		t.Fatal("read project configuration after Git redirected an approved-looking origin to another endpoint")
	}
}

func TestSandboxFileRetainsTheHeldRootAfterABasenameRename(t *testing.T) {
	checkout, _ := gitSandboxCheckout(t, "# held directory\n")
	source := &protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/renamed.git", HTTPSCloneURL: "https://enterprise.example/acme/renamed.git"}
	runGit(t, checkout, "remote", "set-url", "origin", source.SSHCloneURL)
	n := nodeWith(t, node.Config{})
	root := filepath.Dir(filepath.Dir(filepath.Dir(checkout)))
	n.UseProjects(&projects.Checkout{Dir: root})
	file, err := n.SandboxFile(t.Context(), "held", checkout, testProject("acme/renamed", "https://enterprise.example"), source)
	if err != nil || !file.Present || string(file.Bytes) != "# held directory\n" {
		t.Fatalf("held root was replaced by the new basename: %+v %v", file, err)
	}
	if _, err := os.Stat(filepath.Join(root, "enterprise.example", "acme", "renamed")); !os.IsNotExist(err) {
		t.Fatalf("a config read created the new canonical checkout: %v", err)
	}
}
