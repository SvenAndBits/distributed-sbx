package doctor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestHomebrewDiscoveryResolvesSymlinks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prefix  string
		goos    string
		onPath  bool
		chained bool
	}{
		{name: "apple-silicon-path", prefix: "opt/homebrew", goos: "darwin", onPath: true},
		{name: "intel-candidate", prefix: "usr/local", goos: "darwin"},
		{name: "linux-candidate", prefix: "home/linuxbrew/.linuxbrew", goos: "linux"},
		{name: "chained-path", prefix: "opt/homebrew", goos: "darwin", onPath: true, chained: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.machineGOOS = tc.goos
			prefix := filepath.Join(f.root, tc.prefix)
			target := filepath.Join(prefix, "Cellar", "distributed-doctor", "7.8.1", "bin", "distributed-doctor")
			f.write(target, "#!/bin/sh\nprintf '7.8.1\\n'\n")
			if err := os.Chmod(target, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(prefix, "bin", "distributed-doctor")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			link := "../Cellar/distributed-doctor/7.8.1/bin/distributed-doctor"
			if tc.chained {
				opt := filepath.Join(prefix, "opt")
				if err := os.MkdirAll(opt, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../Cellar/distributed-doctor/7.8.1", filepath.Join(opt, "distributed-doctor")); err != nil {
					t.Fatal(err)
				}
				link = "../opt/distributed-doctor/bin/distributed-doctor"
			}
			if err := os.Symlink(link, path); err != nil {
				t.Fatal(err)
			}
			search := f.root
			if tc.onPath {
				search = filepath.Dir(path)
			}
			t.Setenv("PATH", search)
			m := f.machine()
			m.Look = nil
			m.Host.Run = nil
			found, err := doctor.Discover(t.Context(), m)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range found {
				if got.Component != doctor.Doctor {
					continue
				}
				if !got.Present || got.Owner != doctor.Homebrew || got.Package != "distributed-doctor" || got.Version != "7.8.1" {
					t.Fatalf("symlinked formula was not discovered: %+v", got)
				}
				if got.Path != path {
					t.Errorf("discovery replaced the stable symlink: got %q, want %q", got.Path, path)
				}
				return
			}
			t.Fatal("doctor missing from inventory")
		})
	}
}

func TestAnUnresolvableCellarPathDoesNotClaimHomebrewOwnership(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS = "darwin"
	path := filepath.Join(f.root, "Cellar", "distributed-doctor", "7.8.1", "bin", "distributed-doctor")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", path); err != nil {
		t.Fatal(err)
	}
	// The disk can change after PATH lookup; discovery must not infer ownership
	// from a Cellar-shaped path whose target can no longer be resolved.
	f.onPath = map[string]string{"distributed-doctor": path}
	f.fails(path+" --version", "missing binary")
	got := installation(t, f, doctor.Doctor)
	if got.Owner != doctor.Unmanaged || got.Package != "" || got.VersionTrouble == "" {
		t.Fatalf("unresolvable path claimed ownership or a version: %+v", got)
	}
}

// Who installed a component, which is what decides who may take it off again.
//
// Exercised here rather than in the packaging job that installs the real .debs,
// because that job runs inside a container — where the right answer is
// `container`, and it asserts that instead. A fixture can be a Debian machine
// without the suite having to be one.

func TestADaemonDpkgKnowsItPutThere(t *testing.T) {
	f := newFixture(t)

	path := f.installs(setup.Node, "7.2.0")
	f.says("dpkg -S "+path, "distributed-node: "+path)

	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}

	got := installation(t, f, doctor.Node)
	if got.Owner != doctor.Deb {
		t.Errorf("owner is %q, want %q", got.Owner, doctor.Deb)
	}
	if got.Package != "distributed-node" {
		t.Errorf("package is %q, want the name dpkg answered with", got.Package)
	}

	// And the way back is through dpkg rather than over the top of it: writing
	// over a file dpkg installed leaves the package manager describing something
	// that is no longer what it says.
	if !strings.Contains(got.Reinstall(), "apt install --reinstall distributed-node") {
		t.Errorf("a deb is not put back through apt: %q", got.Reinstall())
	}
	if !got.OwnerNeedsPrivilege() {
		t.Error("a deb reinstall is reported as needing no privilege")
	}
}

// A binary nothing on this machine claims. Reported as it is rather than
// guessed at: a release tarball unpacked onto the PATH, a build from a
// checkout and a file copied in by hand are indistinguishable from here, and
// they differ in what an operator may safely do about them.
func TestADaemonNothingClaims(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Node, "7.2.0")

	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}

	got := installation(t, f, doctor.Node)
	if got.Owner != doctor.Unmanaged {
		t.Errorf("owner is %q, want %q", got.Owner, doctor.Unmanaged)
	}
	if got.Package != "" {
		t.Errorf("an unmanaged file is claimed by package %q", got.Package)
	}
}

// installation is one component as this fixture's machine has it.
func installation(t *testing.T, f *fixture, component doctor.Component) doctor.Installation {
	t.Helper()

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}

	for _, found := range installations {
		if found.Component == component {
			if !found.Present {
				t.Fatalf("%s was not found on the fixture's machine", component)
			}

			return found
		}
	}

	t.Fatalf("%s is not among the installations at all", component)

	return doctor.Installation{}
}

// The doctor is one of the things installed on a machine, so it is in its own
// inventory. An old doctor beside a new installation is the skew that reads the
// new one through last release's idea of it and reports confidently, which is
// the one worth naming.
func TestTheDoctorIsInItsOwnInventory(t *testing.T) {
	f := newFixture(t)

	path := filepath.Join(f.root, "usr", "bin", "distributed-doctor")
	f.write(path, "#!/bin/sh\n")
	f.says(path+" --version", "7.1.0")
	f.says("dpkg -S "+path, "distributed-doctor: "+path)

	f.installs(setup.Node, "7.2.0")
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}

	got := installation(t, f, doctor.Doctor)
	if got.Version != "7.1.0" {
		t.Errorf("the doctor's version reads as %q, want the installed one", got.Version)
	}

	// It has no unit in either scope, and an empty Service would read as "the
	// scope questions were asked and everything was off".
	if got.Service != nil {
		t.Errorf("the doctor carries a service: %+v", got.Service)
	}

	// And a doctor behind the node it is diagnosing is a skew like any other.
	skew := result(t, f.check(), "install.version-skew")
	wantStatus(t, skew, doctor.Fail)
	if !strings.Contains(skew.Observed, "doctor") {
		t.Errorf("the skew does not name the doctor: %s", skew.Observed)
	}
}
