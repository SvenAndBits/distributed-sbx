package dockerbuild

import (
	"path/filepath"
	"testing"
)

// One builder per project, named after it, with its state under a directory
// of its own: an operator reading `docker buildx ls` sees which project each
// builder and each cache belongs to.
func TestEachProjectHasItsOwnBuilderAndState(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cases := map[string]string{
		"github.com-101-api":            "distributed-github.com-101-api",
		"git.corp_8443_gitlab-4711-api": "distributed-git.corp_8443_gitlab-4711-api",
		"acme-api":                      "distributed-acme-api",
		"Acme_API":                      "distributed-acme_api",
		"acme/api":                      "distributed-acme-api",
		"../escape":                     "distributed-escape",
		"..":                            "distributed-project",
		"":                              "distributed-project",
		"Grüße":                         "distributed-gr--e",
		"repo.with.dots":                "distributed-repo.with.dots",
	}
	for project, want := range cases {
		b := &Builder{Project: project, StateDir: root}
		if got := b.builderName(); got != want {
			t.Errorf("builderName(%q) = %q, want %q", project, got, want)
		}
		state := b.projectState()
		if filepath.Dir(filepath.Dir(state)) != root {
			t.Errorf("projectState(%q) = %q, want a directory under %q", project, state, root)
		}
		if b.buildxState() != filepath.Join(state, "buildx") {
			t.Errorf("buildxState(%q) = %q, want it beside the project's config", project, b.buildxState())
		}
	}
}

// Two projects are two builders, so neither shares the other's cache.
func TestTwoProjectsAreTwoBuilders(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	one := &Builder{Project: "github.com-101-api", StateDir: root}
	two := &Builder{Project: "github.com-202-api", StateDir: root}
	if one.builderName() == two.builderName() || one.buildxState() == two.buildxState() {
		t.Fatalf("%s and %s share a builder or its state", one.builderName(), two.builderName())
	}
}

func TestInstancesAndRenamesSelectNewBuilders(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	one := &Builder{Project: "gitlab.com-4711-api", StateDir: root}
	for _, key := range []string{"git.corp-4711-api", "gitlab.com-4711-renamed"} {
		two := &Builder{Project: key, StateDir: root}
		if one.Name() == two.Name() || one.projectState() == two.projectState() {
			t.Fatalf("%s and %s share a builder or state", one.Name(), two.Name())
		}
	}
}

// A machine that never ran the shared builder has nothing to remove, and
// says so without going near Docker.
func TestNoLegacyBuilderIsNothingToRemove(t *testing.T) {
	t.Parallel()

	b := &Builder{Project: "github.com-101-api", StateDir: t.TempDir(), Docker: "no-such-docker"}
	if err := b.RemoveLegacyBuilders(t.Context()); err != nil {
		t.Fatalf("RemoveLegacyBuilders on a fresh node = %v", err)
	}
}
