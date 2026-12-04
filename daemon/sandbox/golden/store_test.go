package golden

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	root := setup.DataRoot(t.TempDir())
	if root.Golden() != filepath.Join(string(root), "golden") {
		t.Fatal("golden directory is not beside runtime")
	}
	s, err := Open(root.Golden())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func writeDisk(t *testing.T, b *Build, content string) string {
	t.Helper()
	path := filepath.Join(b.Directory, "working.partial")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func install(t *testing.T, s *Store, key, content string) *Build {
	t.Helper()
	b, err := s.BeginBuild(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Install(key, writeDisk(t, b, content), []string{"postgres:16"}, []string{"redis:7"}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishBuild(*b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRemoveProjectRetainsRenameOwnershipAcrossReopenAndOpenClones(t *testing.T) {
	s := openStore(t)
	builds := map[string]*Build{}
	for _, key := range []string{"old-name", "new-name", "other-project"} {
		project := int64(7)
		if key == "other-project" {
			project = 8
		}
		if err := s.BindProject(key, project); err != nil {
			t.Fatal(err)
		}
		builds[key] = install(t, s, key, key)
	}
	_, held, err := s.Current("old-name")
	if err != nil || held == nil {
		t.Fatalf("open old disk: %v", err)
	}
	t.Cleanup(func() {
		if err := held.Close(); err != nil {
			t.Error(err)
		}
	})
	reopened, err := Open(s.directory)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.RemoveProject(7); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"old-name", "new-name"} {
		if _, err := os.Stat(s.diskPath(key, builds[key].ID)); !os.IsNotExist(err) {
			t.Fatalf("removed project disk still named: %s %v", key, err)
		}
		g, fd, err := reopened.Current(key)
		if err != nil || g != nil || fd != nil {
			t.Fatalf("project removal retained %s: %+v %v %v", key, g, fd, err)
		}
	}
	content, err := io.ReadAll(held)
	if err != nil || string(content) != "old-name" {
		t.Fatalf("open clone source invalidated: %q %v", content, err)
	}
	_, other, err := reopened.Current("other-project")
	if err != nil || other == nil {
		t.Fatalf("removed unrelated project's disk: %v", err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reopened.RemoveProject(7); err != nil {
		t.Fatal(err)
	}
}

func TestGoldenProjectOwnershipRejectsInvalidOrConflictingIDs(t *testing.T) {
	s := openStore(t)
	if err := s.BindProject("key", 0); err == nil {
		t.Fatal("accepted absent project ownership")
	}
	if err := s.BindProject("", 7); err == nil {
		t.Fatal("accepted empty cache key")
	}
	if err := s.BindProject("key", 7); err != nil {
		t.Fatal(err)
	}
	if err := s.BindProject("key", 8); err == nil {
		t.Fatal("rebound another project's key")
	}
	if err := s.RemoveProject(0); err == nil {
		t.Fatal("removed unbound cache entries")
	}
	if err := s.locked(func(m *manifest) error {
		e := m.Entries["key"]
		e.ProjectID = -1
		m.Entries["key"] = e
		return writeJSON(s.manifestPath(), m)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(s.directory); err == nil {
		t.Fatal("accepted a manifest with invalid project ownership")
	}
}

func TestInstallReplaceRemove(t *testing.T) {
	s := openStore(t)
	key := strings.Repeat("org.repo.", 40)
	g, f, err := s.Current(key)
	if err != nil || g != nil || f != nil {
		t.Fatalf("absent: %v %v %v", g, f, err)
	}
	b := install(t, s, key, "first disk")
	g, f, err = s.Current(key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	if g.ID != b.ID || g.BuiltAt.IsZero() || g.SizeBytes != 10 || g.AllocatedBytes <= 0 || !reflect.DeepEqual(g.Skipped, []string{"redis:7"}) {
		t.Fatalf("metadata: %+v", g)
	}
	if err := s.RecordFailure(key, []string{"failed:1"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.directory)
	if err != nil {
		t.Fatal(err)
	}
	failed, fd, err := reopened.Current(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := fd.Close(); err != nil {
		t.Fatal(err)
	}
	if failed.ID != b.ID || !reflect.DeepEqual(failed.FailedRefs, []string{"failed:1"}) {
		t.Fatalf("failure lost disk: %+v", failed)
	}
	second := install(t, reopened, key, "second disk")
	if _, err := os.Stat(s.diskPath(key, b.ID)); !os.IsNotExist(err) {
		t.Fatalf("old disk still named: %v", err)
	}
	data, err := io.ReadAll(f)
	if err != nil || string(data) != "first disk" {
		t.Fatalf("held source: %q %v", data, err)
	}
	current, held, err := reopened.Current(key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(); err != nil {
			t.Error(err)
		}
	})
	if current.ID != second.ID || len(current.FailedRefs) != 0 {
		t.Fatalf("replacement: %+v", current)
	}
	if err := s.Remove(key); err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(held)
	if err != nil || string(data) != "second disk" {
		t.Fatalf("removed source: %q %v", data, err)
	}
	g, fd, err = s.Current(key)
	if err != nil || g != nil || fd != nil {
		t.Fatalf("removed: %v %v %v", g, fd, err)
	}
}

func TestRecoveryPreservesDisksUntilRuntimeAcknowledgment(t *testing.T) {
	s := openStore(t)
	b, err := s.BeginBuild("project")
	if err != nil {
		t.Fatal(err)
	}
	partial := writeDisk(t, b, "attached disk")
	if _, err := s.BeginBuild("project"); err == nil {
		t.Fatal("overwrote live build")
	}
	reopened, err := Open(s.directory)
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := reopened.Recover()
	if err != nil || len(recovery) != 1 || recovery[0] != *b {
		t.Fatalf("recover: %+v %v", recovery, err)
	}
	if err := reopened.Sweep(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(partial); err != nil || string(data) != "attached disk" {
		t.Fatalf("deleted attached disk: %q %v", data, err)
	}
	if err := reopened.Remove("project"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(partial); err != nil {
		t.Fatal(err)
	}
	if err := reopened.FinishBuild(recovery[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Fatalf("partial remains: %v", err)
	}
	if err := reopened.FinishBuild(recovery[0]); err != nil {
		t.Fatal(err)
	}
	next, err := reopened.BeginBuild("project")
	if err != nil {
		t.Fatal(err)
	}
	writeDisk(t, next, "new attached disk")
	if err := reopened.FinishBuild(*b); err == nil {
		t.Fatal("stale cleanup removed new build")
	}
	if _, err := os.Stat(next.Directory); err != nil {
		t.Fatal(err)
	}
}

func TestSweepAndFailedOnlyEntry(t *testing.T) {
	s := openStore(t)
	if err := s.RecordFailure("failed", []string{"bad:1"}); err != nil {
		t.Fatal(err)
	}
	g, f, err := s.Current("failed")
	if err != nil || f != nil || g == nil || g.ID != "" || len(g.FailedRefs) != 1 {
		t.Fatalf("failure only: %+v %v %v", g, f, err)
	}
	b := install(t, s, "kept", "disk")
	unnamed := filepath.Join(s.projectDir("kept"), "unnamed.ext4")
	if err := os.WriteFile(unnamed, []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(s.projectDir("orphan"), "build")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "disk.partial"), []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{unnamed, orphan} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unnamed file remains: %s %v", path, err)
		}
	}
	if _, err := os.Stat(s.diskPath("kept", b.ID)); err != nil {
		t.Fatal(err)
	}
}

func TestMissingAndCorruptArtifactsFail(t *testing.T) {
	for _, damage := range []string{"missing disk", "wrong size", "missing manifest", "corrupt manifest"} {
		t.Run(damage, func(t *testing.T) {
			s := openStore(t)
			b := install(t, s, "key", "disk")
			var err error
			switch damage {
			case "missing disk":
				err = os.Remove(s.diskPath("key", b.ID))
			case "wrong size":
				err = os.Truncate(s.diskPath("key", b.ID), 1)
			case "missing manifest":
				err = os.Remove(s.manifestPath())
			case "corrupt manifest":
				err = os.WriteFile(s.manifestPath(), []byte("{"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Open(s.directory); err == nil {
				t.Fatal("opened damaged store")
			}
			if _, _, err := s.Current("key"); err == nil {
				t.Fatal("ignored damaged store")
			}
			if err := s.Sweep(); err == nil {
				t.Fatal("swept damaged store")
			}
		})
	}
}

func TestRecoveryAfterInterruptedFinish(t *testing.T) {
	s := openStore(t)
	b, err := s.BeginBuild("key")
	if err != nil {
		t.Fatal(err)
	}
	writeDisk(t, b, "disk")
	if err := os.RemoveAll(b.Directory); err != nil {
		t.Fatal(err)
	}
	builds, err := s.Recover()
	if err != nil || len(builds) != 1 {
		t.Fatalf("interrupted finish recovery: %+v %v", builds, err)
	}
	if err := s.FinishBuild(builds[0]); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentStoreInstancesRetainAllFailures(t *testing.T) {
	s := openStore(t)
	other, err := Open(s.directory)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			store := s
			if i%2 == 0 {
				store = other
			}
			key := strings.Repeat("key", i+1)
			if err := store.RecordFailure(key, []string{"failed:1"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := range 12 {
		g, f, err := s.Current(strings.Repeat("key", i+1))
		if err != nil || g == nil || f != nil {
			t.Fatalf("lost concurrent entry: %+v %v %v", g, f, err)
		}
	}
}

func TestInstallRejectsRedirectedOrForeignOutput(t *testing.T) {
	for _, invalid := range []string{"foreign", "symlink", "hardlink"} {
		t.Run(invalid, func(t *testing.T) {
			s := openStore(t)
			b, err := s.BeginBuild("key")
			if err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "disk")
			if err := os.WriteFile(outside, []byte("outside disk"), 0o600); err != nil {
				t.Fatal(err)
			}
			partial := filepath.Join(b.Directory, "working.partial")
			switch invalid {
			case "foreign":
				partial = outside
			case "symlink":
				err = os.Symlink(outside, partial)
			case "hardlink":
				err = os.Link(outside, partial)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Install("key", partial, []string{"image:1"}, nil); err == nil {
				t.Fatal("installed invalid output")
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != "outside disk" {
				t.Fatalf("foreign disk changed: %q %v", data, err)
			}
		})
	}
}
