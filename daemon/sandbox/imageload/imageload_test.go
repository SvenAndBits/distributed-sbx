package imageload

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// stubMSB writes an executable that records its arguments and its stdin and
// then speaks the given script body. The real msb is a runtime this suite
// does not have; what is under test here is exactly what this package owns —
// the argument list, the stream wiring and the error surfacing — and the
// real importer is proven where a runtime exists, in the VM suite.
func stubMSB(t *testing.T, dir, body string) (bin, argsFile, stdinFile string) {
	t.Helper()
	argsFile = filepath.Join(dir, "args")
	stdinFile = filepath.Join(dir, "stdin")
	bin = filepath.Join(dir, "msb")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >" + argsFile +
		"\ncat >" + stdinFile + "\n" + body
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write the stub: %v", err)
	}
	return bin, argsFile, stdinFile
}

func TestLoadPassesTheCompletedArchiveAsInputFile(t *testing.T) {
	dir := t.TempDir()
	bin, argsFile, stdinFile := stubMSB(t, dir, "exit 0\n")
	t.Setenv(setup.MSBPathEnv, bin)

	archive := []byte("the OCI archive bytes, verbatim")
	path := filepath.Join(dir, "image.oci.tar")
	if err := os.WriteFile(path, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	err := Load(t.Context(), "distributed-build/topic-1:latest",
		path, nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read the recorded arguments: %v", err)
	}
	want := "image load --tag distributed-build/topic-1:latest --quiet --input " + path + "\n"
	if string(args) != want {
		t.Fatalf("importer arguments = %q, want %q", args, want)
	}

	stdin, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("read the recorded stdin: %v", err)
	}
	if len(stdin) != 0 {
		t.Fatalf("the importer received stdin %q, want no second archive spool", stdin)
	}
}

func TestAFailedImportSurfacesTheImportersWords(t *testing.T) {
	dir := t.TempDir()
	bin, _, _ := stubMSB(t, dir,
		"echo 'manifest digest mismatch in layer 3' >&2\nexit 1\n")
	t.Setenv(setup.MSBPathEnv, bin)

	err := Load(t.Context(), "distributed-build/topic-1:latest",
		filepath.Join(dir, "image.oci.tar"), nil)
	if err == nil {
		t.Fatal("a failing importer did not fail the load")
	}
	if !strings.Contains(err.Error(), "importing the built image into the runtime failed") {
		t.Fatalf("the failure does not say what failed: %v", err)
	}
	if !strings.Contains(err.Error(), "manifest digest mismatch in layer 3") {
		t.Fatalf("the failure dropped the importer's own words: %v", err)
	}
}

func TestNoRuntimeAnywhereIsANamedFailure(t *testing.T) {
	t.Setenv(setup.MSBPathEnv, "")
	_, err := resolveMSB()
	if err == nil {
		t.Fatal("no msb anywhere still resolved one")
	}
	if !strings.Contains(err.Error(), setup.MSBPathEnv) {
		t.Fatalf("the failure does not name %s: %v", setup.MSBPathEnv, err)
	}
}

// The importer is a child of the node and imports into the node's runtime home,
// not one it inherited from the operator's environment.
func TestTheImporterRunsInTheNodesRuntimeHome(t *testing.T) {
	dir := t.TempDir()
	homeFile := filepath.Join(dir, "home")
	bin, _, _ := stubMSB(t, dir, "printf %s \"$"+setup.RuntimeHomeEnv+"\" >"+homeFile+"\n")
	t.Setenv(setup.MSBPathEnv, bin)
	t.Setenv(setup.RuntimeHomeEnv, filepath.Join(dir, "inherited"))
	root := setup.DataRoot(filepath.Join(sandboxtest.ShortDir(t), "data"))
	if err := root.Use(); err != nil {
		t.Fatal(err)
	}

	if err := Load(t.Context(), "distributed-build/topic-1:latest", filepath.Join(dir, "image.oci.tar"), nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(homeFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != root.Runtime() {
		t.Fatalf("the importer ran with %s=%q, want %q", setup.RuntimeHomeEnv, got, root.Runtime())
	}
}
