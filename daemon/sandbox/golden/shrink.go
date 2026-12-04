package golden

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
)

// ShrinkAndInstall checks and shrinks an offline builder disk, then publishes it
// with the ID recorded by BeginBuild. The caller must stop the VM and release its
// attachments first, serialize build completion with cancellation and removal,
// and call FinishBuild only after runtime stop/delete has completed. On failure,
// the disk and build record remain available for recovery.
func (s *Store) ShrinkAndInstall(ctx context.Context, build Build, diskPath string, tools storage.E2FS, refs, skipped []string) error {
	path, err := filepath.Abs(diskPath)
	if err != nil {
		return fmt.Errorf("resolve golden shrink disk: %w", err)
	}
	if err := s.locked(func(*manifest) error {
		recorded, err := s.loadBuild(build.Key)
		if err != nil {
			return err
		}
		// Caller validation: stale completions must not modify a newer build.
		if *recorded != build {
			return errors.New("golden shrink build identity mismatch")
		}
		if err := directoryOnly(recorded.Directory); err != nil {
			return err
		}
		// Disk integrity: only owned builder disks may be modified in place.
		if filepath.Dir(path) != recorded.Directory {
			return errors.New("golden shrink disk must be in the build directory")
		}
		_, err = regular(path)
		return err
	}); err != nil {
		return err
	}
	partial := path + ".partial"
	// Disk integrity: do not overwrite another output awaiting recovery.
	if _, err := os.Lstat(partial); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("golden partial already exists or cannot be inspected: %s", partial)
	}
	err = shrinkTool(ctx, tools.Dir, "e2fsck", "-f", "-p", "-E", "discard", path)
	var exit *exec.ExitError
	// e2fsck exit 1 reports corrected errors; every other failure prevents publication.
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return err
	}
	if err := shrinkTool(ctx, tools.Dir, "resize2fs", "-M", path); err != nil {
		return err
	}
	if err := shrinkTool(ctx, tools.Dir, "e2fsck", "-f", "-n", path); err != nil {
		return err
	}
	// Caller cancellation: a canceled build must not publish its finished disk.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("install golden disk: %w", err)
	}
	if err := os.Rename(path, partial); err != nil {
		return fmt.Errorf("rename golden partial: %w", err)
	}
	return s.Install(build.Key, partial, refs, skipped)
}

func shrinkTool(ctx context.Context, dir, name string, args ...string) error {
	bin := name
	if dir != "" { // Homebrew's keg-only e2fsprogs are outside PATH.
		bin = filepath.Join(dir, name)
	}
	output, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s golden disk: %w: %s", name, err, output)
	}
	return nil
}
