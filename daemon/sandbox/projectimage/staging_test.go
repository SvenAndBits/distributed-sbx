package projectimage

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestStartupRequiresADedicatedAbsoluteStagingPath(t *testing.T) {
	for _, path := range []string{"", "relative", string(filepath.Separator)} {
		if _, err := New(dockerbuild.Builder{}, path); err == nil || !strings.Contains(err.Error(), "dedicated absolute directory") {
			t.Fatalf("staging %q: %v", path, err)
		}
	}
}

func TestStagingCleanupErrorsAreReturned(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "export-owned")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "image.oci.tar"), []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
	archive := &Archive{Path: filepath.Join(dir, "image.oci.tar")}
	if err := archive.Close(); !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "remove project-image archive") {
		t.Fatalf("archive cleanup = %v, want permission failure", err)
	}
	if _, err := New(dockerbuild.Builder{}, root); !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "remove abandoned project-image staging") {
		t.Fatalf("startup cleanup = %v, want permission failure", err)
	}
}

func TestStartupSweepsOnlyProjectImageStaging(t *testing.T) {
	root := setup.DataRoot(t.TempDir())
	staging := root.ProjectImageStaging()
	old := filepath.Join(staging, "export-old", "image.oci.tar")
	if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	preserved := filepath.Join(root.Runtime(), "preserved")
	if err := os.MkdirAll(filepath.Dir(preserved), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(preserved, []byte("runtime image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dockerbuild.Builder{}, staging); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(staging)
	if err != nil || len(entries) != 0 {
		t.Fatalf("startup staging = %v, %v", entries, err)
	}
	info, err := os.Stat(staging)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("staging permissions: %v, %v", info, err)
	}
	if got, err := os.ReadFile(preserved); err != nil || string(got) != "runtime image" {
		t.Fatalf("runtime changed: %q, %v", got, err)
	}
}

// A real surviving child keeps the old output FD across startup unlink. Pipes
// mark exactly when it has written and when it may write again; no timing waits.
func TestStartupUnlinksAnOrphanExportersOpenFile(t *testing.T) {
	staging := filepath.Join(t.TempDir(), "staging")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath, err := os.MkdirTemp(staging, "export-")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(oldPath, "image.oci.tar"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	child := exec.CommandContext(t.Context(), "bash", "-c", "printf old >&3; echo ready; read -r release; printf orphan >&3; echo done")
	child.ExtraFiles = []*os.File{file}
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil { // A failed assertion must release and join the child.
			if err := input.Close(); err != nil {
				t.Error(err)
			}
			if err := child.Wait(); err != nil {
				t.Error(err)
			}
		}
	})
	reader := bufio.NewReader(output)
	if got, err := reader.ReadString('\n'); err != nil || got != "ready\n" {
		t.Fatalf("child ready: %q, %v", got, err)
	}
	if _, err := New(dockerbuild.Builder{}, staging); err != nil {
		t.Fatal(err)
	}
	fresh, err := os.MkdirTemp(staging, "export-")
	if err != nil {
		t.Fatal(err)
	}
	if fresh == oldPath {
		t.Fatal("reused abandoned operation path")
	}
	newPath := filepath.Join(fresh, "image.oci.tar")
	if err := os.WriteFile(newPath, []byte("new archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Write([]byte("release\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := reader.ReadString('\n'); err != nil || got != "done\n" {
		t.Fatalf("child done: %q, %v", got, err)
	}
	if got, err := os.ReadFile(newPath); err != nil || string(got) != "new archive" {
		t.Fatalf("new archive changed: %q, %v", got, err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("orphan recreated pathname: %v", err)
	}
	old := make([]byte, len("oldorphan"))
	if _, err := file.ReadAt(old, 0); err != nil || string(old) != "oldorphan" {
		t.Fatalf("old FD not written: %q, %v", old, err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
}
