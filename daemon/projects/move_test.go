package projects_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// gitRepo makes a real repository at dir with origin set to remote, or with no
// origin when remote is empty.
func gitRepo(t *testing.T, dir, remote string) {
	t.Helper()

	run := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if out, err := exec.CommandContext(t.Context(), "git", "init", "--quiet", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if remote != "" {
		run("remote", "add", "origin", remote)
	}
}

func origin(t *testing.T, dir string) string {
	t.Helper()

	out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		t.Fatalf("read origin of %s: %v", dir, err)
	}

	return strings.TrimSpace(string(out))
}

func movedSource() protocol.RepositorySource {
	return protocol.RepositorySource{SSHCloneURL: "git@github.com:newco/build-runners.git", HTTPSCloneURL: "https://github.com/newco/build-runners.git"}
}

// A checkout of the moved repository answers to its new name, in the shape its
// origin already had; asked again, it is already moved.
func TestMovingRepointsACheckoutOfTheOldName(t *testing.T) {
	t.Parallel()

	for _, remote := range []struct{ before, after string }{
		{"https://github.com/Oldco/build-runners.git", "https://github.com/newco/build-runners.git"},
		{"git@github.com:oldco/Build-Runners", "git@github.com:newco/build-runners"},
	} {
		checkout := &projects.Checkout{Dir: t.TempDir()}
		dir := filepath.Join(checkout.Dir, "github.com", "Oldco", "build-runners")
		gitRepo(t, dir, remote.before)

		for range 2 {
			result, err := checkout.Move(t.Context(), githubProject("Oldco/build-runners"), githubProject("newco/build-runners"), movedSource())
			if err != nil {
				t.Fatalf("move: %v", err)
			}
			if result != (protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveMoved}) {
				t.Fatalf("result = %+v", result)
			}
			if got := origin(t, dir); got != remote.after {
				t.Fatalf("origin = %q, want %q", got, remote.after)
			}
		}
	}
}

// The directory alone does not prove repository identity: a foreign checkout
// or one without an origin must be left alone.
func TestMovingLeavesACheckoutOfAnotherRepositoryAlone(t *testing.T) {
	t.Parallel()

	checkout := &projects.Checkout{Dir: t.TempDir()}
	dir := filepath.Join(checkout.Dir, "github.com", "Oldco", "build-runners")
	gitRepo(t, dir, "https://github.com/someone/build-runners.git")

	result, err := checkout.Move(t.Context(), githubProject("Oldco/build-runners"), githubProject("newco/build-runners"), movedSource())
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if result != (protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}) {
		t.Fatalf("result = %+v", result)
	}
	if got := origin(t, dir); got != "https://github.com/someone/build-runners.git" {
		t.Fatalf("origin changed to %q", got)
	}

	bare := &projects.Checkout{Dir: t.TempDir()}
	gitRepo(t, filepath.Join(bare.Dir, "github.com", "Oldco", "build-runners"), "")
	result, err = bare.Move(t.Context(), githubProject("Oldco/build-runners"), githubProject("newco/build-runners"), movedSource())
	if err != nil || result != (protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}) {
		t.Fatalf("a checkout with no origin = %+v, err %v", result, err)
	}
}

// A node with no checkout of the repository has nothing to move.
func TestMovingWithNoCheckoutIsAbsent(t *testing.T) {
	t.Parallel()

	checkout := &projects.Checkout{Dir: t.TempDir()}
	result, err := checkout.Move(t.Context(), githubProject("Oldco/build-runners"), githubProject("newco/build-runners"), movedSource())
	if err != nil || result != (protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}) {
		t.Fatalf("result = %+v, err %v", result, err)
	}
}

func TestMoveDistinguishesAnUnmanagedDirectoryFromBrokenGitMetadata(t *testing.T) {
	t.Parallel()
	checkout := &projects.Checkout{Dir: t.TempDir()}
	dir := filepath.Join(checkout.Dir, "github.com", "Oldco", "build-runners")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := checkout.Move(t.Context(), githubProject("Oldco/build-runners"), githubProject("newco/build-runners"), movedSource())
	if err != nil || result.Outcome != protocol.ProjectMoveAbsent {
		t.Fatalf("unmanaged directory: %+v, %v", result, err)
	}
	metadata := filepath.Join(dir, ".git")
	const broken = "gitdir: missing-target\n"
	if err := os.WriteFile(metadata, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkout.Move(t.Context(), githubProject("Oldco/build-runners"), githubProject("newco/build-runners"), movedSource()); err == nil {
		t.Fatal("broken repository metadata was reported as an absent checkout")
	}
	data, err := os.ReadFile(metadata)
	if err != nil || string(data) != broken {
		t.Fatalf("failed move changed repository metadata: %q, %v", data, err)
	}
}

// An https origin with a credential written into it — a password, or a token
// as the user name — is not repointed: the new URL would be an argument to
// git, in the process table.
func TestMovingLeavesAnOriginWithACredentialAlone(t *testing.T) {
	t.Parallel()

	for _, remote := range []string{
		"https://me:ghp_secret@github.com/Oldco/build-runners.git",
		"https://ghp_secret@github.com/Oldco/build-runners.git",
	} {
		checkout := &projects.Checkout{Dir: t.TempDir()}
		dir := filepath.Join(checkout.Dir, "github.com", "Oldco", "build-runners")
		gitRepo(t, dir, remote)

		result, err := checkout.Move(t.Context(), githubProject("Oldco/build-runners"), githubProject("newco/build-runners"), movedSource())
		if err != nil {
			t.Fatalf("move: %v", err)
		}
		if result != (protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveKept}) {
			t.Fatalf("%s: result = %+v", remote, result)
		}
		if got := origin(t, dir); got != remote {
			t.Fatalf("origin changed to %q", got)
		}
	}
}

func TestMovingChecksTheProviderEndpointAndPreservesTheDirectory(t *testing.T) {
	t.Parallel()
	source := protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/new/api.git", HTTPSCloneURL: "https://enterprise.example/new/api.git"}
	for _, tc := range []struct {
		origin string
		want   protocol.ProjectMoveOutcome
	}{
		{"ssh://deploy@ssh.enterprise.example:2222/old/api.git", protocol.ProjectMoveMoved},
		{"https://enterprise.example/old/api.git", protocol.ProjectMoveMoved},
		{"ssh://deploy@foreign.example:2222/old/api.git", protocol.ProjectMoveAbsent},
		{"ssh://deploy@ssh.enterprise.example:22/old/api.git", protocol.ProjectMoveAbsent},
		{"ssh://other@ssh.enterprise.example:2222/old/api.git", protocol.ProjectMoveAbsent},
		{"https://foreign.example/old/api.git", protocol.ProjectMoveAbsent},
		{"ssh://deploy@foreign.example:2222/new/api.git", protocol.ProjectMoveAbsent},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			checkout := &projects.Checkout{Dir: t.TempDir()}
			dir := filepath.Join(checkout.Dir, "enterprise.example", "old", "api")
			gitRepo(t, dir, tc.origin)
			from, to := githubProject("old/api"), githubProject("new/api")
			from.Instance, to.Instance = "https://enterprise.example", "https://enterprise.example"
			result, err := checkout.Move(t.Context(), from, to, source)
			if err != nil || result.Outcome != tc.want {
				t.Fatalf("move = %+v %v", result, err)
			}
			got := origin(t, dir)
			if tc.want == protocol.ProjectMoveMoved {
				if !source.MatchesProjectRemote(to, got) {
					t.Fatalf("retargeted origin left approved endpoint: %s", got)
				}
			} else if got != tc.origin {
				t.Fatalf("foreign origin changed to %s", got)
			}
		})
	}
}

func TestMovingRejectsGitURLRewritesBeforeChangingOrigin(t *testing.T) {
	t.Parallel()
	source := protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/new/api.git", HTTPSCloneURL: "https://enterprise.example/new/api.git"}
	const before = "ssh://deploy@ssh.enterprise.example:2222/old/api.git"
	for _, tc := range []struct{ prefix, replacement string }{
		{before, "ssh://deploy@foreign.example:2222/old/api.git"},
		{before, "ssh://deploy@ssh.enterprise.example:2222/other/api.git"},
		{source.SSHCloneURL, "ssh://deploy@foreign.example:2222/new/api.git"},
	} {
		checkout := &projects.Checkout{Dir: t.TempDir()}
		dir := filepath.Join(checkout.Dir, "enterprise.example", "old", "api")
		gitRepo(t, dir, before)
		if out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "config", "url."+tc.replacement+".insteadOf", tc.prefix).CombinedOutput(); err != nil {
			t.Fatalf("set Git URL rewrite: %v\n%s", err, out)
		}
		from, to := githubProject("old/api"), githubProject("new/api")
		from.Instance, to.Instance = "https://enterprise.example", "https://enterprise.example"
		result, err := checkout.Move(t.Context(), from, to, source)
		if err != nil || result.Outcome != protocol.ProjectMoveAbsent || origin(t, dir) != before {
			t.Fatalf("URL rewrite changed a checkout: %+v %v", result, err)
		}
	}
}
