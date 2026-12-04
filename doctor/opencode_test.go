package doctor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodeserver/locatetest"
	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func writeOpenCodeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeDoctorReportsAStoreOpenCodeHasNotCreated(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	located := locatetest.InHome(home)
	located.Database = filepath.Join(home, "data", "opencode", "opencode.db")
	executable := filepath.Join(locatetest.Install(t, located), "opencode")
	machine := Machine{Host: setup.Host{Home: home}}
	installation := Installation{Component: Node, Present: true, Service: &Service{Active: setup.User, Env: map[string]string{"HOME": home, "PATH": filepath.Dir(executable)}}}
	database := located.Database
	store := func() Result {
		t.Helper()
		for _, result := range openCodeChecks(t.Context(), machine, installation) {
			if result.Check == "node.opencode.store" {
				return result
			}
		}
		t.Fatal("no OpenCode store result")
		return Result{}
	}
	if result := store(); result.Status != Warn || !strings.Contains(result.Observed, database) || result.Repair == nil {
		t.Fatalf("missing store not reported: %+v", result)
	}
	writeOpenCodeFixture(t, database, "")
	if result := store(); result.Status != Pass {
		t.Fatalf("existing store not accepted: %+v", result)
	}
}

// A user unit without a PATH entry runs with the user manager's PATH, not the
// doctor's: a doctor run through sudo has root's. The doctor searches the node
// user's install directories, then systemd's defaults.
func TestOpenCodeDoctorSearchesSystemdsDefaultPathForAUnitWithoutPath(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	root := t.TempDir()
	// An opencode only in the node user's home is not on systemd's default
	// PATH, so the node would not find it and neither may the doctor.
	for _, executable := range []string{filepath.Join(home, ".opencode", "bin", "opencode"), filepath.Join(root, "usr", "bin", "opencode")} {
		if err := os.MkdirAll(filepath.Dir(executable), 0o755); err != nil {
			t.Fatal(err)
		}
		testexec.Write(t, executable, "#!/bin/sh\nexit 1\n")
	}
	machine := Machine{Host: setup.Host{Home: home, Root: root}, Look: func(string) (string, error) {
		t.Fatal("searched the doctor's own PATH")
		return "", nil
	}}
	installation := Installation{Component: Node, Present: true, Service: &Service{Active: setup.User, Env: map[string]string{"HOME": home}}}
	path, searchPath, err := openCodeExecutable(machine, installation)
	if want := filepath.Join(root, "usr", "bin", "opencode"); err != nil || path != want {
		t.Fatalf("opencode = %q, %v, want %s", path, err, want)
	}
	var directories []string
	for _, directory := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		directories = append(directories, filepath.Join(root, directory))
	}
	if want := strings.Join(directories, ":"); searchPath != want {
		t.Fatalf("search PATH = %q, want %q", searchPath, want)
	}
}

// npm and pnpm install opencode as a /bin/sh shim that runs dirname, sed and
// uname before the CLI. The doctor runs it with the service's PATH, so the
// shim finds those tools and the version check passes.
func TestOpenCodeDoctorRunsAShellShimWithTheServicePath(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cli := filepath.Join(locatetest.Install(t, locatetest.InHome(home)), "opencode")
	bin := t.TempDir()
	testexec.Write(t, filepath.Join(bin, "opencode"), `#!/bin/sh
set -e
basedir=$(dirname "$(echo "$0" | sed -e 's,x,x,g')")
system=$(uname -a)
test -d "$basedir" && test -n "$system"
exec '`+cli+`' "$@"
`)
	machine := Machine{Host: setup.Host{Home: home}}
	installation := Installation{Component: Node, Present: true, Service: &Service{Active: setup.User, Env: map[string]string{"HOME": home, "PATH": bin + ":" + os.Getenv("PATH")}}}
	for _, result := range openCodeChecks(t.Context(), machine, installation) {
		if result.Check == "node.opencode.version" {
			if result.Status != Pass {
				t.Fatalf("shim not run with the service's PATH: %+v", result)
			}
			return
		}
	}
	t.Fatal("no OpenCode version result")
}

// A doctor that is neither root nor the owner of the node's home does not run
// the node's opencode: it would run as the wrong user with the node's HOME.
// The root directory stands in for a home another user owns.
func TestOpenCodeDoctorDoesNotRunOpenCodeAsAnotherUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root: a root doctor switches to the owner of the node's home instead")
	}
	t.Parallel()
	home := "/"
	if owner, err := openCodeHomeOwner(home); err != nil || owner == uint32(os.Geteuid()) {
		t.Fatalf("precondition: %s belongs to another user: uid %d, %v", home, owner, err)
	}
	log := filepath.Join(t.TempDir(), "invocations")
	executable := filepath.Join(t.TempDir(), "opencode")
	testexec.Write(t, executable, "#!/bin/sh\necho run >> "+log+"\n")
	machine := Machine{Host: setup.Host{Home: home}}
	installation := Installation{Component: Node, Present: true, Service: &Service{Active: setup.User, Env: map[string]string{"HOME": home, "PATH": filepath.Dir(executable)}}}
	var version Result
	for _, result := range openCodeChecks(t.Context(), machine, installation) {
		if result.Check == "node.opencode.version" {
			version = result
		}
	}
	if version.Status != Fail || !strings.Contains(version.Observed, "run the doctor as root or as the node's user") {
		t.Fatalf("version result = %+v", version)
	}
	if _, err := os.Stat(log); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("opencode ran as another user: %v", err)
	}
}

// An opencode that does not run is reported with its error and no
// replacement; one that runs and reports an unsupported version is offered
// one.
func TestOpenCodeDoctorSeparatesAFailedVersionRunFromAnUnsupportedVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, script, observed string
		repair                 bool
	}{
		{"run failed", "#!/bin/sh\necho 'cannot load the CLI' >&2\nexit 3\n", "Could not read the version of OpenCode", false},
		{"unsupported", "#!/bin/sh\necho 'opencode v1.4.0'\n", `does not report a supported stable V2 version: "opencode v1.4.0"`, true},
		{"below minimum", "#!/bin/sh\necho 'opencode v2.2.4'\n", `does not report a supported stable V2 version: "opencode v2.2.4"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			bin := t.TempDir()
			testexec.Write(t, filepath.Join(bin, "opencode"), tc.script)
			machine := Machine{Host: setup.Host{Home: home}}
			installation := Installation{Component: Node, Present: true, Service: &Service{Active: setup.User, Env: map[string]string{"HOME": home, "PATH": bin + ":" + os.Getenv("PATH")}}}
			var version *Result
			for _, result := range openCodeChecks(t.Context(), machine, installation) {
				if result.Check == "node.opencode.version" {
					version = &result
				}
			}
			if version == nil || version.Status != Fail || !strings.Contains(version.Observed, tc.observed) || (version.Repair != nil) != tc.repair {
				t.Fatalf("version result = %+v", version)
			}
			if version.Expected != "installed OpenCode uses the full native stable CLI at version 2.2.6 or newer" {
				t.Fatalf("version expectation = %q", version.Expected)
			}
			if tc.repair && version.Repair.What != "replace this executable with the full standalone OpenCode CLI version 2.2.6 or newer" {
				t.Fatalf("version repair = %+v", version.Repair)
			}
			if !tc.repair && !strings.Contains(version.Observed, "exit status 3") {
				t.Fatalf("the run error is not reported: %q", version.Observed)
			}
		})
	}
}

// An unreadable service environment leaves the node's opencode unknown: the
// version check says it was skipped and why.
func TestOpenCodeDoctorReportsASkippedVersionCheckWithoutTheServiceEnvironment(t *testing.T) {
	t.Parallel()
	machine := Machine{Host: setup.Host{Home: t.TempDir()}}
	installation := Installation{Component: Node, Present: true, Service: &Service{Active: setup.User, EnvPath: "/etc/distributed/node.env", EnvTrouble: "permission denied"}}
	var version *Result
	for _, result := range openCodeChecks(t.Context(), machine, installation) {
		if result.Check == "node.opencode.version" {
			version = &result
		}
	}
	want := "Skipped: could not read the node service environment /etc/distributed/node.env: permission denied"
	if version == nil || version.Status != Warn || !strings.Contains(version.Observed, want) {
		t.Fatalf("version result = %+v, want a warning containing %q", version, want)
	}
}
