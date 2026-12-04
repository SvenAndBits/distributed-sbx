package opencodeserver

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
)

// An OpenCode query starts in the HOME of the environment it runs with, or in
// "/" without one, never in this process's directory: a root doctor running
// the node user's opencode starts in /root, which that user cannot read.
func TestQueriesStartInTheEnvironmentsHome(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	executable := filepath.Join(dir, "opencode")
	testexec.Write(t, executable, "#!"+bash+"\npwd\n")
	home := t.TempDir()
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"home", []string{"HOME=" + home}, home},
		{"no home", nil, "/"},
		{"relative home", []string{"HOME=relative"}, "/"},
	} {
		got, err := Version(t.Context(), executable, tc.env, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s: opencode started in %q, want %q", tc.name, got, tc.want)
		}
	}
}
