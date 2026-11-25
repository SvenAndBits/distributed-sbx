package storage

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Clone seeds a new working disk from an open, offline ext4 template. Keeping
// the descriptor open lets a golden-store replacement unlink the template while
// this operation still reads it. The source descriptor remains owned by the caller.
func (e E2FS) Clone(ctx context.Context, src *os.File, dst string, capacity int64) error {
	return e.clone(ctx, src, dst, capacity, cloneFile)
}

func (e E2FS) clone(ctx context.Context, src *os.File, dst string, capacity int64, clone func(*os.File, string) (*os.File, error)) (resultErr error) {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("clone disk: %w", err)
	}
	info, err := src.Stat()
	if err != nil {
		return fmt.Errorf("stat clone source: %w", err)
	}
	// Caller validation: a template must be a raw disk file, not a device/directory.
	if !info.Mode().IsRegular() {
		return errors.New("clone source must be a regular file")
	}
	// Disk integrity: cloning must never truncate the template's filesystem.
	if capacity < info.Size() {
		return fmt.Errorf("clone capacity %d bytes is smaller than source size %d bytes", capacity, info.Size())
	}
	out, err := clone(src, dst)
	defer func() {
		if out != nil {
			resultErr = errors.Join(resultErr, out.Close())
		}
	}()
	// Hosts without reflink support (or with the template on another filesystem)
	// still seed disks through a sparse copy; other failures must reach the caller.
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) {
		if out == nil {
			out, err = os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
			if err != nil {
				return fmt.Errorf("create clone candidate: %w", err)
			}
		}
		if err := sparseCopy(ctx, out, src); err != nil {
			return err
		}
		// Sparse copying can end in a hole, which does not extend the file.
		err = out.Truncate(info.Size())
	}
	if err != nil {
		return fmt.Errorf("clone ext4 image: %w", err)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync clone candidate: %w", err)
	}
	err = out.Close()
	out = nil
	if err != nil {
		return fmt.Errorf("close clone candidate: %w", err)
	}
	// Keep the template's UUID: tune2fs -U on checksummed ext4 rewrites every
	// group descriptor and defeats sharing. agentd init::mount_disk resolves the
	// runtime disk id to a device path; distributed-docker-storage.service only
	// requires those mounted paths and never selects a disk by filesystem UUID.
	if err := e.repairImage(ctx, dst); err != nil {
		return err
	}
	if err := os.Truncate(dst, capacity); err != nil {
		return fmt.Errorf("set clone capacity: %w", err)
	}
	if err := e.tool(ctx, "resize2fs", dst); err != nil {
		return err
	}
	return e.tool(ctx, "e2fsck", "-f", "-n", dst)
}
