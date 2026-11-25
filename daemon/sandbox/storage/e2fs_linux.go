package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// sparseCopy walks the source's allocated ranges with SEEK_DATA/SEEK_HOLE, so
// the copy costs the allocated data rather than the disk's whole capacity. A
// filesystem that does not report extents falls back to the portable zero scan.
func sparseCopy(ctx context.Context, out, in *os.File) error {
	size, err := in.Seek(0, io.SeekEnd)
	if err != nil {
		return fmt.Errorf("measure source: %w", err)
	}
	fd := int(in.Fd())
	const chunk = 4 << 20
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("copy disk: %w", err)
		}
		start, err := unix.Seek(fd, offset, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			return nil // Only holes remain.
		}
		if err != nil {
			return zeroScanCopy(ctx, out, in, offset)
		}
		end, err := unix.Seek(fd, start, unix.SEEK_HOLE)
		if err != nil {
			return fmt.Errorf("seek source hole: %w", err)
		}
		if _, err := in.Seek(start, io.SeekStart); err != nil {
			return fmt.Errorf("seek source data: %w", err)
		}
		if _, err := out.Seek(start, io.SeekStart); err != nil {
			return fmt.Errorf("seek candidate data: %w", err)
		}
		for start < end {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("copy disk: %w", err)
			}
			n := min(end-start, chunk)
			if _, err := io.CopyN(out, in, n); err != nil {
				return fmt.Errorf("copy source extent: %w", err)
			}
			start += n
		}
		offset = end
	}
	return nil
}
