package sandboxcap

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The figures are the real bytes under the runtime's two storage
// directories, and an absent directory is a genuine zero.
func TestDiskUsageWeighsSnapshotsAndVolumes(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	write := func(rel string, size int) {
		t.Helper()
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("snapshots/tpc_a.img", 1000)
	write("snapshots/deep/tpc_b.img", 500)
	write("sandboxes/tpc_a/disk.img", 2048)

	disk := DiskUsage(home)
	if !disk.Known || disk.Trouble != "" {
		t.Fatalf("disk = %+v, want known with no trouble", disk)
	}
	if disk.SnapshotBytes != 1500 {
		t.Errorf("snapshots = %d bytes, want 1500", disk.SnapshotBytes)
	}
	if disk.VolumeBytes != 2048 {
		t.Errorf("volumes = %d bytes, want 2048", disk.VolumeBytes)
	}
}

func TestDiskUsageOfAnEmptyRuntimeIsZeroNotTrouble(t *testing.T) {
	t.Parallel()

	disk := DiskUsage(t.TempDir())
	if !disk.Known || disk.Trouble != "" {
		t.Fatalf("disk = %+v, want known with no trouble", disk)
	}
	if disk.SnapshotBytes != 0 || disk.VolumeBytes != 0 {
		t.Errorf("disk = %+v, want genuine zeros", disk)
	}
}

// A walk that fails is reported as trouble — SBX-17's failure behavior says
// unknown, never a zero pretending to be a measurement.
func TestDiskUsageFailureIsTroubleNotZero(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	locked := filepath.Join(home, "snapshots", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(locked, "tpc.img"), make([]byte, 64), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	disk := DiskUsage(home)
	if !disk.Known {
		t.Fatalf("disk = %+v, want known: the runtime is there, its size is not", disk)
	}
	if disk.Trouble == "" || !strings.Contains(disk.Trouble, "cannot be read") {
		t.Errorf("trouble = %q, want the failure named", disk.Trouble)
	}
}

// removingFS is a real directory whose listing of one directory removes a
// path under it from disk right after the listing was read: the runtime
// removing a sandbox's file while a health poll walks the volumes.
type removingFS struct {
	fs.FS
	listed string
	remove string
}

func (r removingFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(r.FS, name)
	if name == r.listed {
		if removeErr := os.RemoveAll(r.remove); removeErr != nil {
			return nil, removeErr
		}
	}
	return entries, err
}

// A file or a directory that is listed and then removed before the walk reaches
// it weighs nothing; everything else under the directory is still counted, and
// the measurement is not reported as an absent directory's zero.
func TestDiskUsageSkipsWhatIsRemovedDuringTheWalk(t *testing.T) {
	t.Parallel()

	for _, gone := range []string{"tpc_a/disk.img", "tpc_b"} {
		t.Run(gone, func(t *testing.T) {
			t.Parallel()

			volumes := t.TempDir()
			for rel, size := range map[string]int{"tpc_a/disk.img": 4096, "tpc_a/config.json": 100, "tpc_b/disk.img": 2048, "tpc_c/disk.img": 1000} {
				path := filepath.Join(volumes, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			fsys := removingFS{
				FS:     os.DirFS(volumes),
				listed: filepath.Dir(gone),
				remove: filepath.Join(volumes, gone),
			}
			total, err := fsBytes(fsys, volumes)
			if err != nil {
				t.Fatalf("walk: %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(volumes, gone)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("precondition: %s was not removed during the walk: %v", gone, statErr)
			}
			want := map[string]uint64{"tpc_a/disk.img": 100 + 2048 + 1000, "tpc_b": 4096 + 100 + 1000}[gone]
			if total != want {
				t.Fatalf("total = %d bytes, want %d: everything but the removed %s", total, want, gone)
			}
		})
	}
}

// A sandbox's logs link to the data root's log directory is not followed: the
// logs are not the sandbox's storage.
func TestDiskUsageDoesNotFollowTheLogsLink(t *testing.T) {
	t.Parallel()

	data := t.TempDir()
	home := filepath.Join(data, "runtime")
	sandbox := filepath.Join(home, "sandboxes", "distributed-topic-tpc_a-g1")
	logs := filepath.Join(data, "logs", "distributed-topic-tpc_a-g1")
	for _, dir := range []string{sandbox, logs} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sandbox, "disk.img"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logs, "runtime.log"), make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(logs, filepath.Join(sandbox, "logs")); err != nil {
		t.Fatal(err)
	}

	disk := DiskUsage(home)
	if !disk.Known || disk.Trouble != "" {
		t.Fatalf("disk = %+v, want known with no trouble", disk)
	}
	if disk.VolumeBytes != 2048 {
		t.Fatalf("volumes = %d bytes, want 2048: the sandbox's disk without its linked logs", disk.VolumeBytes)
	}
}
