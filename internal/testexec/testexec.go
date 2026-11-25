// Package testexec prepares executable fixtures and isolated executable paths.
package testexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// Path makes a private PATH containing only the named real executables. Tests
// can exercise a missing CLI without depending on the machine's installed tools.
func Path(t testing.TB, names ...string) string {
	t.Helper()
	dir, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		executable, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("locate %s: %v", name, err)
		}
		if err := os.Symlink(executable, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Write writes an executable file at path, holding syscall.ForkLock for the
// whole write.
//
// Without the lock, running the file fails intermittently with
// `fork/exec …: text file busy` (Go issue 22315). A fork made by another
// goroutine while this write's descriptor is open gives the child a copy of
// it; O_CLOEXEC closes that copy at the child's exec, not at the fork, and
// Linux refuses to exec a file that any process has open for writing. Tests
// run in parallel, so the racing fork is another test starting a process.
//
// The standard library takes ForkLock for writing around every fork it makes
// and documents creating descriptors under its read lock for exactly this, so
// no fork of this process can happen between the open and the close. Renaming
// a finished file into place would not help: the inode carries the writer.
func Write(t testing.TB, path, content string) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}
