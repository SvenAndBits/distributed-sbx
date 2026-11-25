package doctor

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGitlabToolAbsentIsNotANodeFailure(t *testing.T) {
	m := Machine{Look: func(name string) (string, error) {
		if name != "glab" {
			t.Fatalf("looked for %q", name)
		}
		return "", exec.ErrNotFound
	}}
	if results := gitlabToolChecks(t.Context(), m); len(results) != 0 {
		t.Fatalf("optional CLI absence produced findings: %+v", results)
	}
}

func TestGitlabToolReportsRealVersion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GLAB_CONFIG_DIR", filepath.Join(home, ".config", "glab-cli"))
	t.Setenv("GLAB_SEND_TELEMETRY", "false")
	path, err := exec.LookPath("glab")
	if err != nil {
		t.Fatalf("GitLab CLI is required by this test; run through devbox: %v", err)
	}
	results := gitlabToolChecks(t.Context(), Machine{Look: func(string) (string, error) { return path, nil }})
	if len(results) != 1 || results[0].Status != Pass || results[0].Check != "node.gitlab.tool" {
		t.Fatalf("results=%+v", results)
	}
	if len(results[0].Evidence) != 2 || results[0].Evidence[0] != path {
		t.Fatalf("version evidence=%q", results[0].Evidence)
	}
}

func TestGitlabToolBrokenExecutableIsOnlyAWarning(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "removed-glab")
	results := gitlabToolChecks(t.Context(), Machine{Look: func(string) (string, error) { return missing, nil }})
	if len(results) != 1 || results[0].Status != Warn {
		t.Fatalf("optional broken CLI results=%+v", results)
	}
}
