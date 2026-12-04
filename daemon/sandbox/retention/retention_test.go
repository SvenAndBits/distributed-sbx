package retention_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/retention"
)

// now is the sweep's clock; files are aged relative to it with os.Chtimes.
var now = time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

func write(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// age sets a directory's modification time, which every file written into it
// moved to the real clock, to age before the sweep's clock.
func age(t *testing.T, dir string, age time.Duration) {
	t.Helper()
	at := now.Add(-age)
	if err := os.Chtimes(dir, at, at); err != nil {
		t.Fatal(err)
	}
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func sweeper(root string, active ...string) retention.Sweeper {
	return retention.Sweeper{
		Root:   root,
		MaxAge: retention.MaxAge,
		Active: func(context.Context) (map[string]bool, error) {
			names := map[string]bool{}
			for _, name := range active {
				names[name] = true
			}
			return names, nil
		},
		Current: func(name string) bool { return name == "samples.jsonl" },
		Now:     func() time.Time { return now },
	}
}

func TestSweepDeletesExpiredFilesAndRemovedSandboxes(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	expired := retention.MaxAge + time.Minute
	fresh := retention.MaxAge - time.Minute

	// A running sandbox: its current file survives however old it is; an
	// expired archive goes, a fresh one stays.
	runningCurrent := filepath.Join(root, "running", "samples.jsonl")
	runningOld := filepath.Join(root, "running", "samples-1.jsonl.gz")
	runningNew := filepath.Join(root, "running", "samples-2.jsonl.gz")
	write(t, runningCurrent, 3*retention.MaxAge)
	write(t, runningOld, expired)
	write(t, runningNew, fresh)

	// A removed sandbox whose files have all expired: the directory goes.
	goneCurrent := filepath.Join(root, "gone", "samples.jsonl")
	write(t, goneCurrent, expired)
	write(t, filepath.Join(root, "gone", "samples-1.jsonl.gz"), expired)
	age(t, filepath.Join(root, "gone"), expired)

	// A removed sandbox with one file still inside the period keeps it.
	recentOld := filepath.Join(root, "recent", "samples-1.jsonl.gz")
	recentNew := filepath.Join(root, "recent", "samples.jsonl")
	write(t, recentOld, expired)
	write(t, recentNew, fresh)
	age(t, filepath.Join(root, "recent"), fresh)

	// A file directly under the root is not a sandbox's and is left alone.
	stray := filepath.Join(root, "README")
	write(t, stray, expired)

	if err := sweeper(root, "running").Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	for path, want := range map[string]bool{
		runningCurrent:              true,
		runningOld:                  false,
		runningNew:                  true,
		filepath.Join(root, "gone"): false,
		recentOld:                   false,
		recentNew:                   true,
		stray:                       true,
	} {
		if got := exists(t, path); got != want {
			t.Errorf("%s exists = %v, want %v", path, got, want)
		}
	}
}

func TestSweepKeepsAnActiveSandboxDirectoryWithNoFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := filepath.Join(root, "starting")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	age(t, dir, retention.MaxAge+time.Minute)
	if err := sweeper(root, "starting").Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !exists(t, dir) {
		t.Fatal("the active sandbox's directory was removed")
	}
	if err := sweeper(root).Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if exists(t, dir) {
		t.Fatal("an inactive empty sandbox directory unchanged for the period was kept")
	}
}

// A directory made for a sandbox that does not exist yet is empty and not
// active: it stays until it has been unchanged for the period, so a sweep
// between its creation and the sandbox's never takes it away.
func TestSweepKeepsARecentlyCreatedEmptyDirectory(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := filepath.Join(root, "creating")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	age(t, dir, retention.MaxAge-time.Minute)
	if err := sweeper(root).Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !exists(t, dir) {
		t.Fatal("an empty directory created within the period was removed")
	}
}

// Without the set of sandboxes in use, every file is a live one as far as the
// sweep knows: it deletes nothing and says why.
func TestSweepDeletesNothingWhenTheActiveSandboxesAreUnknown(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	expired := filepath.Join(root, "running", "samples.jsonl")
	write(t, expired, 3*retention.MaxAge)
	age(t, filepath.Join(root, "running"), 3*retention.MaxAge)
	refused := errors.New("the runtime did not answer")
	s := sweeper(root)
	s.Active = func(context.Context) (map[string]bool, error) { return nil, refused }
	if err := s.Sweep(t.Context()); !errors.Is(err, refused) {
		t.Fatalf("sweep = %v, want the listing's failure", err)
	}
	if !exists(t, expired) {
		t.Fatal("a sweep that could not list the active sandboxes deleted a file")
	}
}

func TestSweepWithoutRootIsNotAnError(t *testing.T) {
	t.Parallel()

	if err := sweeper(filepath.Join(t.TempDir(), "absent")).Sweep(t.Context()); err != nil {
		t.Fatalf("sweep of a missing root: %v", err)
	}
}
