package vm_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/retention"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
)

func TestIsLiveLogNamesTheRuntimesLiveFilesOnly(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"runtime.log":                            true,
		"exec.log":                               true,
		"kernel.log":                             true,
		"boot-error.json":                        true,
		"log-dir.lock":                           true,
		"runtime.log.1":                          true,
		"runtime.log.4":                          true,
		"exec.log.1":                             true,
		"exec.log.4":                             true,
		"runtime.log.5":                          false,
		"runtime.log.0":                          false,
		"kernel.log.1":                           false,
		"runtime.log.20261018T143005Z":           false,
		"runtime.log.20261018T143005Z-1":         false,
		"exec.log.20261018T143005Z.gz":           false,
		"kernel.log.20261018T143005Z.gz.partial": false,
		"boot-error.json.tmp":                    false,
	} {
		if got := vm.IsLiveLog(name); got != want {
			t.Errorf("IsLiveLog(%q) = %v, want %v", name, got, want)
		}
	}
}

// The node's log sweeper over a real directory: every archive form goes by
// modification time once expired, whatever sandbox it belongs to; a sandbox the
// runtime still holds, or whose directory changed within the period, keeps its
// live files however old; a sandbox that is gone loses all of them and then its
// directory; nothing outside the log root is touched.
func TestLogSweepDeletesArchivesByAgeAndKeepsAHeldSandboxsLiveFiles(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	expired := retention.MaxAge + time.Minute
	fresh := retention.MaxAge - time.Minute
	data := t.TempDir()
	root := filepath.Join(data, "logs")
	write := func(path string, age time.Duration) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	touch := func(dir string, age time.Duration) {
		t.Helper()
		at := now.Add(-age)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}

	live := []string{
		"runtime.log", "runtime.log.1", "runtime.log.2", "runtime.log.3", "runtime.log.4",
		"exec.log", "exec.log.1", "exec.log.4", "kernel.log", "boot-error.json", "log-dir.lock",
	}
	archives := []string{
		"runtime.log.20261017T090000Z",
		"runtime.log.20261017T090000Z-1",
		"exec.log.20261017T090000Z.gz",
		"kernel.log.20261017T090000Z.gz.partial",
		"kernel.log.20261017T091500Z.gz",
	}

	held := filepath.Join(root, "distributed-topic-tpc_held-g1")
	for _, name := range live {
		write(filepath.Join(held, name), 3*retention.MaxAge)
	}
	for _, name := range archives {
		write(filepath.Join(held, name), expired)
	}
	freshArchive := filepath.Join(held, "runtime.log.20261019T110000Z.gz")
	write(freshArchive, fresh)

	gone := filepath.Join(root, "distributed-topic-tpc_gone-g1")
	for _, name := range append(append([]string{}, live...), archives...) {
		write(filepath.Join(gone, name), expired)
	}
	touch(gone, expired)

	// A removed sandbox whose directory changed inside the period: its
	// archives are aged one by one, and its live files are kept, as a
	// sandbox the runtime does not list yet may be starting in it.
	recent := filepath.Join(root, "distributed-topic-tpc_recent-g2")
	recentLive := filepath.Join(recent, "runtime.log")
	recentLock := filepath.Join(recent, "log-dir.lock")
	recentArchive := filepath.Join(recent, "kernel.log.20261017T090000Z.gz")
	write(recentLive, expired)
	write(recentLock, 3*retention.MaxAge)
	write(recentArchive, expired)
	touch(recent, fresh)

	// Beside the log root, in the data root: the runtime home and the
	// instrumentation directory are never the log sweeper's.
	outside := filepath.Join(data, "runtime", "sandboxes", "distributed-topic-tpc_gone-g1", "runtime.log.20261017T090000Z.gz")
	write(outside, expired)

	sweeper := retention.Sweeper{
		Root:   root,
		MaxAge: retention.MaxAge,
		Active: func(context.Context) (map[string]bool, error) {
			return map[string]bool{"distributed-topic-tpc_held-g1": true}, nil
		},
		Current: vm.IsLiveLog,
		Now:     func() time.Time { return now },
	}
	if err := sweeper.Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	present := func(path string) bool {
		t.Helper()
		_, err := os.Lstat(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return err == nil
	}
	for _, name := range live {
		if !present(filepath.Join(held, name)) {
			t.Errorf("the held sandbox's live %s was deleted", name)
		}
	}
	for _, name := range archives {
		if present(filepath.Join(held, name)) {
			t.Errorf("the held sandbox's expired archive %s was kept", name)
		}
	}
	if !present(freshArchive) {
		t.Error("an archive inside the period was deleted")
	}
	if present(gone) {
		t.Error("the directory of a sandbox that is gone, all of it expired, was kept")
	}
	if !present(recentLive) || !present(recentLock) {
		t.Error("the live files of a directory changed within the period were deleted")
	}
	if present(recentArchive) {
		t.Error("an expired archive in a directory changed within the period was kept")
	}
	if !present(outside) {
		t.Error("the sweep deleted a file outside the log root")
	}
}
