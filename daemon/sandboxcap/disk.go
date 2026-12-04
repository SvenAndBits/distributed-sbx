package sandboxcap

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// DiskUsage is SBX-17's storage accounting: what the sandbox runtime's
// snapshots and volumes hold on disk, in integer bytes, walked fresh on every
// health poll. It lives here beside the capability probe because both read
// the runtime home the node keeps the runtime's state in — `snapshots/` for
// topic snapshots and `sandboxes/` for the live VM volumes, the layout the SDK
// lays out on first use.
//
// The runtime's logs are not counted. A sandbox's `logs` entry is a link to
// its directory under the data root's log directory (setup.DataRoot.Logs),
// which the walk does not follow: the logs outlive the sandbox and are deleted
// by age, so they are not storage a sandbox's removal gives back.
//
// runtimeHome is setup.DataRoot.Runtime. A directory that does not exist yet
// weighs a genuine zero — a runtime that has never snapshotted holds nothing —
// while a walk that fails reports Trouble, never a zero pretending to be a
// measurement.
func DiskUsage(runtimeHome string) protocol.SandboxDisk {
	snapshots, snapErr := dirBytes(filepath.Join(runtimeHome, "snapshots"))
	volumes, volErr := dirBytes(filepath.Join(runtimeHome, "sandboxes"))
	if err := errors.Join(snapErr, volErr); err != nil {
		return protocol.SandboxDisk{
			Known:   true,
			Trouble: fmt.Sprintf("sandbox disk usage cannot be read: %s", err),
		}
	}

	return protocol.SandboxDisk{
		Known:         true,
		SnapshotBytes: snapshots,
		VolumeBytes:   volumes,
	}
}

// dirBytes is the summed size of every regular file under dir. A dir that is
// not there is zero — nothing stored is nothing weighed — and any other
// failure is the caller's to report as unknown.
func dirBytes(dir string) (uint64, error) {
	return fsBytes(os.DirFS(dir), dir)
}

// fsBytes is dirBytes over fsys, the directory named dir in its errors.
// Symbolic links are neither followed nor counted.
func fsBytes(fsys fs.FS, dir string) (uint64, error) {
	var total uint64
	err := fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			// The runtime removes files and directories while the walk runs:
			// one that was listed and is gone weighs nothing. Only the
			// directory itself being absent is reported, as a zero below.
			if path != "." && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("sizing %s: %w", filepath.Join(dir, path), err)
		}
		total += uint64(info.Size())
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("walking %s: %w", dir, err)
	}
	return total, nil
}
