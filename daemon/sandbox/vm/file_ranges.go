//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// StatRange answers guest metadata without imposing the whole-file limit.
func (f *Files) StatRange(ctx context.Context, root, p string) (files.RangeInfo, error) {
	at, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return files.RangeInfo{}, err
	}
	st, err := f.stat(ctx, at, p)
	if err != nil {
		return files.RangeInfo{}, err
	}
	// Caller validation: directories and special files are not byte ranges.
	const fileTypeMask = 0o170000
	const regularFile = 0o100000
	if st.IsDir || st.Mode&fileTypeMask != regularFile {
		return files.RangeInfo{}, fmt.Errorf("read %q: %w", p, files.ErrNotAFile)
	}
	return files.RangeInfo{
		Inode: st.Inode, Size: st.Size, ModTime: st.ModTime,
		Token: files.RangeToken(st.Inode, st.Size, st.ModTime),
	}, nil
}

// OpenRange uses the agent's distinct offset-read request. An old running agent
// refuses it rather than interpreting it as a whole-file read starting at zero.
func (f *Files) OpenRange(ctx context.Context, root, p string, offset, length int64) (io.ReadCloser, error) {
	// Caller validation: negative positions cannot be converted to SDK uint64s.
	if offset < 0 || length < 0 {
		return nil, fmt.Errorf("read range %q: offset and length must not be negative", p)
	}
	at, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return nil, err
	}
	stream, err := f.sb.FS().ReadRangeStream(ctx, at, uint64(offset), uint64(length))
	if err != nil {
		return nil, fmt.Errorf("open range %q in the sandbox (offset reads require the current guest agent): %w", p, err)
	}
	return &guestRangeReader{guestReader: guestReader{ctx: ctx, stream: stream}}, nil
}

type guestRangeReader struct{ guestReader }

func (r *guestRangeReader) Read(p []byte) (int, error) {
	n, err := r.guestReader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("read sandbox file range (offset reads require the current guest agent): %w", err)
	}
	return n, err
}
