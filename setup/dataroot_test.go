package setup_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestResolveDataRootDefaultsUnderTheNodesStateDirectory(t *testing.T) {
	home := t.TempDir()

	root, err := setup.ResolveDataRoot("", home)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".distributed", "data"); string(root) != want {
		t.Fatalf("default data root = %q, want %q", root, want)
	}
	if want := filepath.Join(home, ".distributed", "data", "runtime"); root.Runtime() != want {
		t.Fatalf("runtime home = %q, want %q", root.Runtime(), want)
	}
	if strings.Contains(root.Runtime(), ".microsandbox") {
		t.Fatalf("the default runtime home %s is the stock runtime's", root.Runtime())
	}
	// Instrumentation sits beside the runtime home, never inside it.
	if want := filepath.Join(home, ".distributed", "data", "instrumentation"); root.Instrumentation() != want {
		t.Fatalf("instrumentation directory = %q, want %q", root.Instrumentation(), want)
	}
	// So do the runtime's logs, which outlive the sandbox directory in it.
	if want := filepath.Join(home, ".distributed", "data", "logs"); root.Logs() != want {
		t.Fatalf("log directory = %q, want %q", root.Logs(), want)
	}
	if want := filepath.Join(home, ".distributed", "data", "golden"); root.Golden() != want {
		t.Fatalf("golden directory = %q, want %q", root.Golden(), want)
	}
	if want := filepath.Join(home, ".distributed", "data", "project-image-staging"); root.ProjectImageStaging() != want {
		t.Fatalf("project-image staging = %q, want %q", root.ProjectImageStaging(), want)
	}
}

func TestResolveDataRootTakesAConfiguredDirectory(t *testing.T) {
	dir := t.TempDir()
	root, err := setup.ResolveDataRoot(dir+"/", "/home/op")
	if err != nil {
		t.Fatal(err)
	}
	if string(root) != dir {
		t.Fatalf("data root = %q, want the configured path, cleaned", root)
	}
	if root.Runtime() != filepath.Join(dir, "runtime") {
		t.Fatalf("runtime home = %q", root.Runtime())
	}
	if root.Golden() != filepath.Join(dir, "golden") {
		t.Fatalf("golden directory = %q", root.Golden())
	}
}

// A configured root must exist: the node creates only its subdirectories.
func TestResolveDataRootRefusesAConfiguredDirectoryThatIsNotThere(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	_, err := setup.ResolveDataRoot(missing, "/home/op")
	if err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a missing configured root: %v; want a refusal naming %s", err, missing)
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Fatalf("resolving created %s: %v", missing, statErr)
	}

	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := setup.ResolveDataRoot(file, "/home/op"); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("a configured root that is a file: %v", err)
	}
}

// The runtime's longest socket path under a data root R is
// R + "/runtime/run/sandboxes/" + 24 hex digits + "/control.sock": len(R)+60
// bytes, which must be shorter than sun_path — 108 bytes on Linux, 104 on
// macOS — so R may be 47 and 43 bytes long.
func TestCheckSocketPathsHoldsTheRuntimesLongestSocketToSunPath(t *testing.T) {
	for _, tc := range []struct {
		goos           string
		longest, limit int
	}{
		{"linux", 47, 108},
		{"darwin", 43, 104},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			fits := setup.DataRoot("/" + strings.Repeat("a", tc.longest-1))
			if err := fits.CheckSocketPaths(tc.goos); err != nil {
				t.Fatalf("a %d-byte root was refused: %v", len(fits), err)
			}
			long := fits + "b"
			err := long.CheckSocketPaths(tc.goos)
			if err == nil {
				t.Fatalf("a %d-byte root was accepted", len(long))
			}
			for _, want := range []string{
				fmt.Sprintf("%d bytes", len(long)+60), fmt.Sprintf("shorter than %d bytes", tc.limit),
				fmt.Sprintf("at most %d bytes", tc.longest), setup.DataDirEnv,
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q: %v", want, err)
				}
			}
		})
	}
}

func TestUseRefusesARootTooLongForTheRuntimesSockets(t *testing.T) {
	t.Setenv(setup.RuntimeHomeEnv, "/unchanged")
	root := setup.DataRoot(filepath.Join(t.TempDir(), strings.Repeat("d", 120)))

	if err := root.Use(); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("Use of a %d-byte root: %v", len(root), err)
	}
	if _, err := os.Stat(root.Runtime()); !os.IsNotExist(err) {
		t.Fatalf("a refused Use created %s: %v", root.Runtime(), err)
	}
	if got := os.Getenv(setup.RuntimeHomeEnv); got != "/unchanged" {
		t.Fatalf("a refused Use changed %s to %q", setup.RuntimeHomeEnv, got)
	}
}

func TestResolveDataRootRejectsARelativePath(t *testing.T) {
	for _, configured := range []string{"data", "./data", "~/data"} {
		_, err := setup.ResolveDataRoot(configured, "/home/op")
		if err == nil {
			t.Fatalf("%s=%q was accepted", setup.DataDirEnv, configured)
		}
		if !strings.Contains(err.Error(), setup.DataDirEnv) || !strings.Contains(err.Error(), "absolute") {
			t.Fatalf("the refusal of %q does not state the requirement: %v", configured, err)
		}
	}
}

func TestResolveDataRootWithoutAHomeNeedsTheSetting(t *testing.T) {
	if _, err := setup.ResolveDataRoot("", ""); err == nil || !strings.Contains(err.Error(), setup.DataDirEnv) {
		t.Fatalf("an unknown home resolved a default data root: %v", err)
	}
}

func TestDataRootFromEnvReadsTheSetting(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	t.Setenv(setup.DataDirEnv, "")
	root, err := setup.DataRootFromEnv()
	if err != nil || root != setup.DefaultDataRoot(home) {
		t.Fatalf("unset: data root %q, %v; want the default under %s", root, err, home)
	}

	configured := t.TempDir()
	t.Setenv(setup.DataDirEnv, configured)
	root, err = setup.DataRootFromEnv()
	if err != nil || string(root) != configured {
		t.Fatalf("set: data root %q, %v; want %s", root, err, configured)
	}

	t.Setenv(setup.DataDirEnv, "relative")
	if _, err := setup.DataRootFromEnv(); err == nil {
		t.Fatal("a relative setting was accepted")
	}
}

// The node points the runtime at its own home whatever it inherited, and every
// child it starts reads the same value: asked of a real child process.
func TestUseReplacesAnInheritedRuntimeHomeForChildren(t *testing.T) {
	t.Setenv(setup.RuntimeHomeEnv, filepath.Join(t.TempDir(), "inherited"))
	root := setup.DataRoot(filepath.Join(sandboxtest.ShortDir(t), "drive", "distributed"))

	if err := root.Use(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(root.Runtime())
	if err != nil {
		t.Fatalf("the runtime home was not created: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("runtime home is %v, want a 0700 directory", info.Mode())
	}
	out, err := exec.CommandContext(t.Context(), "sh", "-c", `printf %s "$`+setup.RuntimeHomeEnv+`"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != root.Runtime() {
		t.Fatalf("a child read %s=%q, want %q", setup.RuntimeHomeEnv, out, root.Runtime())
	}
}

func TestUseNamesARuntimeHomeItCannotCreate(t *testing.T) {
	blocked := filepath.Join(sandboxtest.ShortDir(t), "a-file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(setup.RuntimeHomeEnv, "/unchanged")
	root := setup.DataRoot(blocked)

	err := root.Use()
	if err == nil || !strings.Contains(err.Error(), root.Runtime()) {
		t.Fatalf("Use under a file: %v; want a refusal naming %s", err, root.Runtime())
	}
	if got := os.Getenv(setup.RuntimeHomeEnv); got != "/unchanged" {
		t.Fatalf("a refused Use changed %s to %q", setup.RuntimeHomeEnv, got)
	}
}
