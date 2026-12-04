package node

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// GuestReadBlockSize amortizes parsers' small header reads into bounded guest
// requests. Only one block is retained, irrespective of the file's size.
const GuestReadBlockSize = 64 << 10

// NewGuestReaderAt returns an operation-scoped random reader and its initial
// metadata. Each cache fill validates the snapshot before and after reading.
// The caller must keep ctx alive until parsing finishes; nothing is cached on
// the node beyond this reader's lifetime.
func NewGuestReaderAt(ctx context.Context, guest GuestFiles, root, path string) (io.ReaderAt, files.RangeInfo, error) {
	info, err := guest.StatRange(ctx, root, path)
	if err != nil {
		return nil, files.RangeInfo{}, fmt.Errorf("stat sandbox file %q for details: %w", path, err)
	}
	read := func(offset, length int64) ([]byte, error) {
		validate := func() error {
			current, err := guest.StatRange(ctx, root, path)
			if err != nil {
				return fmt.Errorf("validate sandbox file %q for details: %w", path, err)
			}
			// Disk integrity: never combine blocks from different guest versions.
			if current.Inode != info.Inode || current.Size != info.Size || !current.ModTime.Equal(info.ModTime) {
				return fmt.Errorf("file %q changed while reading details", path)
			}
			return nil
		}
		if err := validate(); err != nil {
			return nil, err
		}
		r, err := guest.OpenRange(ctx, root, path, offset, length)
		if err != nil {
			return nil, fmt.Errorf("open sandbox file %q for details: %w", path, err)
		}
		body := make([]byte, length)
		_, err = io.ReadFull(r, body)
		if closeErr := r.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, fmt.Errorf("read range %q in the sandbox: %w", path, err)
		}
		if err := validate(); err != nil {
			return nil, err
		}
		return body, nil
	}
	return &guestReaderAt{size: info.Size, read: read}, info, nil
}

type guestReaderAt struct {
	mu    sync.Mutex
	size  int64
	read  func(offset, length int64) ([]byte, error)
	start int64
	block []byte
}

func (r *guestReaderAt) ReadAt(p []byte, offset int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Caller validation: ReaderAt does not accept negative offsets.
	if offset < 0 {
		return 0, fmt.Errorf("read offset must not be negative")
	}
	n := 0
	for len(p) > 0 {
		if offset >= r.size {
			return n, io.EOF
		}
		if offset < r.start || offset >= r.start+int64(len(r.block)) {
			start := offset / GuestReadBlockSize * GuestReadBlockSize
			block, err := r.read(start, min(int64(GuestReadBlockSize), r.size-start))
			if err != nil {
				return n, err
			}
			r.start, r.block = start, block
		}
		copied := copy(p, r.block[offset-r.start:])
		p, offset, n = p[copied:], offset+int64(copied), n+copied
	}
	return n, nil
}
