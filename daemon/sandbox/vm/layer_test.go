package vm

import (
	"strings"
	"testing"
)

// The strict image contract's decision, tested against a probe rather than a
// real guest: given what is on PATH, does preparation pass, and when it fails
// does it name exactly what is missing. The probe against a real VM is
// exercised in the sandboxvm suite; this is the logic on its own.

func TestCheckRequirementsPassesWhenEverythingIsPresent(t *testing.T) {
	if err := checkRequirements(func(string) bool { return true }); err != nil {
		t.Errorf("an image with the whole userland was refused: %v", err)
	}
}

func TestCheckRequirementsNamesTheMissingTool(t *testing.T) {
	// git and sh are there; gh is not — the shape of a base image with the repo
	// tooling but not the CLI.
	present := func(tool string) bool { return tool != "gh" }

	err := checkRequirements(present)
	if err == nil {
		t.Fatal("an image missing gh was accepted")
	}
	if !strings.Contains(err.Error(), "gh") {
		t.Errorf("the error %q does not name gh", err)
	}
	if !strings.Contains(err.Error(), "base image is missing") || !strings.Contains(err.Error(), "PATH") {
		t.Errorf("the error %q is not the contract's specific message", err)
	}
	// Present tools are not named as missing.
	if strings.Contains(err.Error(), "git") || strings.Contains(err.Error(), "`sh`") {
		t.Errorf("the error %q names a tool that was present", err)
	}
}

func TestCheckRequirementsNamesEveryMissingToolAtOnce(t *testing.T) {
	// Only sh is present: the operator should hear about git and gh in one pass,
	// not one round trip per tool.
	present := func(tool string) bool { return tool == "sh" }

	err := checkRequirements(present)
	if err == nil {
		t.Fatal("an image missing git and gh was accepted")
	}
	for _, want := range []string{"git", "gh"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not name the missing %q", err, want)
		}
	}
}

// A custom image is held to its declaration: every declared harness's
// executable has to be there, every absent one is named at once, and an empty
// declaration checks nothing.
func TestCheckDeclaredHarnessesHoldsTheImageToItsWord(t *testing.T) {
	t.Parallel()

	binaryOf := func(name string) (string, bool) {
		switch name {
		case "claude-code":
			return "claude", true
		case "opencode":
			return "opencode", true
		default:
			return "", false
		}
	}

	if err := checkDeclaredHarnesses(nil, binaryOf, func(string) bool { return false }); err != nil {
		t.Fatalf("an empty declaration probed something: %v", err)
	}
	if err := checkDeclaredHarnesses([]string{"claude-code", "opencode"}, binaryOf,
		func(string) bool { return true }); err != nil {
		t.Fatalf("a truthful image was refused: %v", err)
	}

	err := checkDeclaredHarnesses([]string{"claude-code", "opencode"}, binaryOf,
		func(tool string) bool { return tool == "claude" })
	if err == nil || !strings.Contains(err.Error(), "`opencode` (for the declared opencode harness)") ||
		strings.Contains(err.Error(), "`claude`") {
		t.Fatalf("err = %v, want exactly the missing executable named", err)
	}

	both := checkDeclaredHarnesses([]string{"claude-code", "opencode"}, binaryOf,
		func(string) bool { return false })
	if both == nil || !strings.Contains(both.Error(), "`claude`") || !strings.Contains(both.Error(), "`opencode`") {
		t.Fatalf("err = %v, want every absent executable at once", both)
	}

	if err := checkDeclaredHarnesses([]string{"cursor"}, binaryOf,
		func(string) bool { return true }); err == nil ||
		!strings.Contains(err.Error(), "no adapter in this release") {
		t.Fatalf("err = %v, want the two-lists-disagree finding", err)
	}
}
