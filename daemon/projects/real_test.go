//go:build realgh

// The one thing the rest of this package's tests cannot prove: that the command
// this daemon ships with still does what the daemon expects of it.
//
// Everywhere else, the checkout command is a shell script a test wrote — which
// is the right way to test everything on this side of the boundary, and proves
// nothing at all about the other side. `gh repo clone <repo> <dir>` is a
// contract with a binary somebody else releases, and the only way to know it
// still takes its arguments in that order and still leaves a repository at that
// path is to run it.
//
// Behind a build tag because it needs the network and a credential, so it is
// out of `make test`. `make e2e-checkout` is how it is asked for; CI does not
// run it.
//
// It clones this repository. Not the tap: a workflow's own token reaches the
// repository it belongs to and nothing else, so the tap would need a
// longer-lived credential to test something no more real.

package projects_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
)

// theRepository is what gets fetched. This one, because CI already has a token
// for it and because a test that clones somebody else's repository is a test
// that fails when they rename a branch.
const theRepository = "SvenAndBits/distributed-sbx"

func TestTheShippedCheckoutCommandFetchesARealRepository(t *testing.T) {
	checkout := &projects.Checkout{
		Dir: t.TempDir(),
		// The default, verbatim. A test that passed its own arguments would be
		// testing arguments nobody ships.
		Argv: []string{"gh", "repo", "clone"},
	}

	if !checkout.Possible() {
		t.Fatal("gh is not on PATH, so this suite cannot do the only thing it is for")
	}

	where, fetched, err := checkout.Ensure(t.Context(), githubProject(theRepository), nil)
	if err != nil {
		t.Fatalf("check out %s: %v", theRepository, err)
	}
	if !fetched {
		t.Error("fetched = false on a directory that did not exist")
	}

	// Pin the instance and full namespace layout against the shipped command.
	if want := filepath.Join(checkout.Dir, "github.com", "SvenAndBits", "distributed-sbx"); where != want {
		t.Errorf("checked out to %s, want %s", where, want)
	}

	// A repository rather than a directory: gh could succeed, leave something
	// behind, and still not have cloned anything.
	if _, err := os.Stat(filepath.Join(where, ".git")); err != nil {
		t.Errorf("%s is not a git repository: %v", where, err)
	}
	// And this repository rather than any repository.
	if _, err := os.Stat(filepath.Join(where, "AGENTS.md")); err != nil {
		t.Errorf("%s does not look like %s: %v", where, theRepository, err)
	}

	// Asked again, it is already there. This is the ordinary case in service —
	// a project is fetched once and worked in for weeks — and the one where a
	// second clone over the top would destroy work.
	again, fetchedAgain, err := checkout.Ensure(t.Context(), githubProject(theRepository), nil)
	if err != nil {
		t.Fatalf("check out %s a second time: %v", theRepository, err)
	}
	if fetchedAgain {
		t.Error("fetched = true for a directory that was already there")
	}
	if again != where {
		t.Errorf("second answer %s, want %s", again, where)
	}
}
