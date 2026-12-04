package projectimage_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/projectimage"
)

// The preflight's build dimension, on the builder the node actually ships.
//
// It is a PATH lookup and nothing else — no daemon is contacted and no build
// is started — which is what lets the create dialog ask it while an operator
// waits. Both answers matter: the create dialog reports "yes" from this and
// the failure sentence from the other, and until now neither was exercised on
// the shipped type.
func TestTheShippedBuilderAnswersFromThePath(t *testing.T) {
	t.Parallel()

	// A real executable on a PATH of our own, so the test does not depend on
	// whether this machine happens to have Docker.
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write the stand-in docker: %v", err)
	}

	found, err := projectimage.New(dockerbuild.Builder{Docker: docker, StateDir: dir}, filepath.Join(t.TempDir(), "staging"))
	if err != nil {
		t.Fatal(err)
	}
	if err := found.Available(); err != nil {
		t.Errorf("Available() = %v, want nil for a docker that is right there", err)
	}

	missing, err := projectimage.New(dockerbuild.Builder{
		Docker: filepath.Join(dir, "no-such-docker"), StateDir: dir,
	}, filepath.Join(t.TempDir(), "staging"))
	if err != nil {
		t.Fatal(err)
	}
	err = missing.Available()
	if err == nil {
		t.Fatal("Available() = nil for a docker that is not on the PATH")
	}
	// The sentence reaches the create dialog, so it says which fix it is.
	if !strings.Contains(err.Error(), "cannot build a project Dockerfile") ||
		!strings.Contains(err.Error(), "no-such-docker") {
		t.Errorf("Available() = %q, want it to name the missing docker and what it blocks", err)
	}
}
