package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strings"
)

// gitlabToolChecks inspects an installed optional CLI. Absence is not a finding:
// GitHub and ad-hoc topics do not require glab. Topic preparation, not doctor,
// checks the node user's authentication against the selected GitLab instance.
func gitlabToolChecks(ctx context.Context, m Machine) []Result {
	path, err := m.look("glab")
	// Optional dependency: a node that does not use GitLab does not need this CLI.
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []Result{warn(Node, "node.gitlab.tool", fmt.Sprintf("Could not locate the optional GitLab CLI: %v.", err),
			"an installed GitLab CLI is executable", nil)}
	}
	answer, err := m.run(ctx, path, "--version")
	// Caller validation: a present but broken optional CLI affects GitLab checkout, not node health.
	if err != nil || !strings.HasPrefix(answer, "glab ") {
		observed := "The optional GitLab CLI did not report its version."
		if err != nil {
			observed = fmt.Sprintf("Could not run the optional GitLab CLI: %v.", err)
		}
		return []Result{warn(Node, "node.gitlab.tool", observed, "the installed GitLab CLI reports its version",
			&Repair{What: "reinstall glab if this node will prepare GitLab project topics"}, path)}
	}
	return []Result{pass(Node, "node.gitlab.tool", "The optional GitLab CLI reports its version.",
		"the installed GitLab CLI reports its version", path, answer)}
}
