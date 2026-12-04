package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

func runCreate(t *testing.T, at string, dir bool) error {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "bash", "-c", createCommand(at, dir)).CombinedOutput()
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		return createResult(at, exited.ExitCode(), string(out))
	}
	if err != nil {
		t.Fatal(err)
	}
	return createResult(at, 0, string(out))
}

func TestCreateCommandMakesNestedEntriesWithoutReplacing(t *testing.T) {
	root := t.TempDir()
	at := filepath.Join(root, "a ' $(false)", "notes.md")
	if err := runCreate(t, at, false); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(at); err != nil || len(body) != 0 {
		t.Fatalf("new file = %q, %v", body, err)
	}
	if err := os.WriteFile(at, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []bool{false, true} {
		if err := runCreate(t, at, dir); !errors.Is(err, files.ErrExists) {
			t.Fatalf("collision: %v", err)
		}
	}
	if body, err := os.ReadFile(at); err != nil || string(body) != "keep" {
		t.Fatalf("existing file = %q, %v", body, err)
	}
	if err := runCreate(t, filepath.Join(at, "nested", "file"), false); !errors.Is(err, files.ErrNotADir) {
		t.Fatalf("file parent: %v", err)
	}
	dir := filepath.Join(root, "folders", "deep")
	if err := runCreate(t, dir, true); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("new folder = %v, %v", st, err)
	}
	broken := filepath.Join(root, "broken")
	if err := os.Symlink(filepath.Join(root, "absent"), broken); err != nil {
		t.Fatal(err)
	}
	if err := runCreate(t, broken, false); !errors.Is(err, files.ErrExists) {
		t.Fatalf("broken link: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(at))
	if err != nil || len(entries) != 1 || entries[0].Name() != "notes.md" {
		t.Fatalf("temporary file cleanup: %v, %v", entries, err)
	}
}
