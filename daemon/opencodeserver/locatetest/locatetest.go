// Package locatetest installs a scripted opencode CLI for tests on machines
// without the pinned OpenCode. It answers only the queries
// opencodeserver.Locate makes, with fixed
// answers. The opencodev2-tagged tests run Locate against the real CLI.
package locatetest

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
)

// Paths are the answers of the scripted CLI.
type Paths struct {
	// Database, Data, Config and State are what `opencode debug paths` prints.
	Database, Data, Config, State string
	// ServiceEnv is what `opencode service get env` prints.
	ServiceEnv map[string]string
}

// Install writes the scripted opencode into a new directory and returns that
// directory, for a PATH entry. Any query other than Answers'
// fails. The script is written with testexec.Write: a plain write races
// parallel tests' forks and the exec fails with ETXTBSY.
func Install(t testing.TB, p Paths) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!" + bash + "\n" + Answers(t, p) + `echo "scripted opencode does not answer: $*" >&2
exit 2
`
	dir := t.TempDir()
	testexec.Write(t, filepath.Join(dir, "opencode"), script)
	return dir
}

// Answers is a POSIX shell fragment, for a test's own opencode script, that
// answers Locate's queries with p, and the version with the minimum supported
// release, and exits; other arguments fall through.
// Write that script with testexec.Write, for the reason Install gives.
func Answers(t testing.TB, p Paths) string {
	t.Helper()
	serviceEnv := p.ServiceEnv
	if serviceEnv == nil {
		serviceEnv = map[string]string{}
	}
	env, err := json.Marshal(serviceEnv)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`case "$*" in
--version) echo 'opencode v2.2.6'; exit 0 ;;
"service get env") printf '%%s\n' %s; exit 0 ;;
"debug paths") printf 'data       %%s\nconfig     %%s\nstate      %%s\ndb         %%s\n' %s %s %s %s; exit 0 ;;
esac
`, quote(string(env)), quote(p.Data), quote(p.Config), quote(p.State), quote(p.Database))
}

// InHome answers with the default layout under home.
func InHome(home string) Paths {
	data := filepath.Join(home, ".local", "share", "opencode")
	return Paths{
		Database: filepath.Join(data, "opencode.db"), Data: data,
		Config: filepath.Join(home, ".config", "opencode"), State: filepath.Join(home, ".local", "state", "opencode"),
	}
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
