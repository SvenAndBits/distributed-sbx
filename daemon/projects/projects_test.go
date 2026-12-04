package projects_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func githubProject(namespace string) projectidentity.Descriptor {
	return projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: namespace}
}

// The checkout command is an argv, so the whole of this package can be tested
// against a real program that is a shell script: it records every call and
// makes the directory, which is all `gh repo clone` does that matters here.
func fakeGh(t *testing.T, body string) (argv []string, log string) {
	t.Helper()

	dir := t.TempDir()
	log = filepath.Join(dir, "calls")
	script := filepath.Join(dir, "gh")

	program := "#!/bin/sh\nprintf '%s %s\\n' \"$1\" \"$2\" >> " + log + "\n" + body
	if err := os.WriteFile(script, []byte(program), 0o755); err != nil {
		t.Fatalf("write the fake gh: %v", err)
	}

	return []string{script}, log
}

func calls(t *testing.T, log string) []string {
	t.Helper()

	body, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the call log: %v", err)
	}

	return strings.Split(strings.TrimSpace(string(body)), "\n")
}

func TestAProjectIsFetchedTheFirstTimeItIsAskedFor(t *testing.T) {
	argv, log := fakeGh(t, "mkdir \"$2\"\n")
	checkout := &projects.Checkout{Dir: filepath.Join(t.TempDir(), "projects"), Argv: argv}

	dir, fetched, err := checkout.Ensure(context.Background(), githubProject("acme/payments-api"), nil)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !fetched {
		t.Error("the first call should have been the one that fetched it")
	}
	if want := filepath.Join(checkout.Dir, "github.com", "acme", "payments-api"); dir != want {
		t.Errorf("checked out into %s, want %s", dir, want)
	}
	if got := calls(t, log); len(got) != 1 || got[0] != "acme/payments-api "+dir {
		t.Errorf("the command was called %v", got)
	}

	// And the second time it is already there, which is the whole point: a
	// project is fetched once and then it is just a directory.
	again, fetched, err := checkout.Ensure(context.Background(), githubProject("acme/payments-api"), nil)
	if err != nil {
		t.Fatalf("ensure again: %v", err)
	}
	if fetched || again != dir {
		t.Errorf("fetched it twice: %v, %s", fetched, again)
	}
	if got := calls(t, log); len(got) != 1 {
		t.Errorf("the command ran again: %v", got)
	}
}

func TestTwoTopicsStartedAtOnceCheckOutOnce(t *testing.T) {
	argv, log := fakeGh(t, "sleep 0.1\nmkdir -p \"$2\"\n")
	checkout := &projects.Checkout{Dir: filepath.Join(t.TempDir(), "projects"), Argv: argv}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, _, err := checkout.Ensure(context.Background(), githubProject("acme/api"), nil); err != nil {
				t.Errorf("ensure: %v", err)
			}
		})
	}
	wg.Wait()

	if got := calls(t, log); len(got) != 1 {
		t.Errorf("cloned %d times into one directory: %v", len(got), got)
	}
}

func TestANodeWithNothingToCheckOutWithSaysSo(t *testing.T) {
	checkout := &projects.Checkout{Dir: t.TempDir()}

	if checkout.Possible() {
		t.Error("a node with no checkout command should not claim it can")
	}

	_, _, err := checkout.Ensure(context.Background(), githubProject("acme/api"), nil)
	if !errors.Is(err, projects.ErrUnsupported) {
		t.Errorf("ensure: %v, want unsupported", err)
	}

	// It is only the fetching that is impossible. Where the project would go is
	// still an answerable question, and a directory that is already there is
	// still usable.
	dir, err := checkout.Path(githubProject("acme/api"))
	if err != nil {
		t.Fatalf("path: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make it by hand: %v", err)
	}

	found, fetched, err := checkout.Ensure(context.Background(), githubProject("acme/api"), nil)
	if err != nil || fetched || found != dir {
		t.Errorf("ensure: %s, %v, %v", found, fetched, err)
	}
}

func TestARepositoryNameThatIsNotOneIsRefused(t *testing.T) {
	checkout := &projects.Checkout{Dir: t.TempDir(), Argv: []string{"false"}}

	// The last two look like flags rather than names: the repository is
	// appended to the fetch command's argv, so a name starting with a dash is
	// one `gh` reads as an option it was given.
	for _, repo := range []string{
		"", "api", "acme/../../etc", "acme/pay/api", "acme/", "/api",
		"-oProxyCommand=x/api", "acme/--version",
	} {
		if _, err := checkout.Path(githubProject(repo)); !errors.Is(err, projects.ErrInvalid) {
			t.Errorf("path(%q): %v, want invalid", repo, err)
		}
	}
}

func TestACheckoutThatFetchesNothingIsAFailure(t *testing.T) {
	// Exits happily, makes nothing: the shape of a wrapper script that is
	// misconfigured, and the one case where trusting the exit status would put
	// a topic in a directory that does not exist.
	argv, _ := fakeGh(t, "exit 0\n")
	checkout := &projects.Checkout{Dir: filepath.Join(t.TempDir(), "projects"), Argv: argv}

	if _, _, err := checkout.Ensure(context.Background(), githubProject("acme/api"), nil); err == nil {
		t.Fatal("a checkout that left no directory was reported as a success")
	}
}

func TestAFailedCheckoutSaysWhatWentWrong(t *testing.T) {
	argv, _ := fakeGh(t, "echo 'could not resolve host' >&2\nexit 1\n")
	checkout := &projects.Checkout{Dir: filepath.Join(t.TempDir(), "projects"), Argv: argv}

	_, _, err := checkout.Ensure(context.Background(), githubProject("acme/api"), nil)
	if err == nil || !strings.Contains(err.Error(), "could not resolve host") {
		t.Fatalf("ensure: %v, want the command's own complaint in it", err)
	}
}

func TestPathIncludesInstanceAndFullNamespace(t *testing.T) {
	c := &projects.Checkout{Dir: t.TempDir()}
	for _, test := range []struct {
		project projectidentity.Descriptor
		path    string
	}{
		{githubProject("acme/api"), "github.com/acme/api"},
		{projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: "https://git.corp:8443/gitlab", Namespace: "group/sub/api"}, "git.corp_8443_gitlab/group/sub/api"},
	} {
		got, err := c.Path(test.project)
		if want := filepath.Join(c.Dir, filepath.FromSlash(test.path)); err != nil || got != want {
			t.Fatalf("Path(%+v) = %q, %v; want %q", test.project, got, err, want)
		}
	}
}

func TestGitHubCanonicalCheckoutAndProbeRefuseSymlink(t *testing.T) {
	c := &projects.Checkout{Dir: t.TempDir()}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(c.Dir, "github.com")); err != nil {
		t.Fatal(err)
	}
	project := githubProject("acme/api")
	if _, _, err := c.Ensure(t.Context(), project, nil); !errors.Is(err, projects.ErrInvalid) {
		t.Fatalf("checkout accepted symlink: %v", err)
	}
	if _, _, err := c.CheckedOut(t.Context(), project, nil); !errors.Is(err, projects.ErrInvalid) {
		t.Fatalf("probe accepted symlink: %v", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("symlink target changed: %v, %v", entries, err)
	}
}

func TestEnsureAtRetainsExistingOldLayoutDirectory(t *testing.T) {
	argv, log := fakeGh(t, "exit 1\n")
	c := &projects.Checkout{Dir: t.TempDir(), Argv: argv}
	held := filepath.Join(c.Dir, "api")
	if err := os.Mkdir(held, 0o755); err != nil {
		t.Fatal(err)
	}
	got, cloned, err := c.EnsureAt(t.Context(), githubProject("acme/api"), nil, held)
	if err != nil || cloned || got != held || len(calls(t, log)) != 0 {
		t.Fatalf("held directory = %q, %v, %v", got, cloned, err)
	}
	canonical, err := c.Path(githubProject("acme/api"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(canonical); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("held reuse created canonical checkout: %v", err)
	}
}
