package node_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
)

// diskGuestRanges exercises the cache with real file offsets and metadata.
// Only the inaccessible VM transport is replaced in this unit test.
type diskGuestRanges struct {
	stubGuestFiles
	calls int
}

func (*diskGuestRanges) StatRange(_ context.Context, _, path string) (files.RangeInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return files.RangeInfo{}, err
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	return files.RangeInfo{
		Inode: inode, Size: info.Size(), ModTime: info.ModTime(),
		Token: files.RangeToken(inode, info.Size(), info.ModTime()),
	}, nil
}

func (g *diskGuestRanges) OpenRange(_ context.Context, _, path string, offset, length int64) (io.ReadCloser, error) {
	g.calls++
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &diskSection{Reader: io.NewSectionReader(f, offset, length), Closer: f}, nil
}

type diskSection struct {
	io.Reader
	io.Closer
}

func TestGuestReaderAtBoundedCache(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "data")
	data := bytes.Repeat([]byte("0123456789abcdef"), node.GuestReadBlockSize/4)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	g := &diskGuestRanges{}
	r, info, err := node.NewGuestReaderAt(t.Context(), g, root, path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(data)) || info.Token == "" {
		t.Fatalf("metadata: %+v", info)
	}
	for _, offset := range []int64{1, 13, 1024, node.GuestReadBlockSize - 3, int64(len(data)) - 5} {
		p := make([]byte, 8)
		n, err := r.ReadAt(p, offset)
		want := data[offset:min(int64(len(data)), offset+8)]
		if !bytes.Equal(p[:n], want) || (n < len(p) && !errors.Is(err, io.EOF)) || (n == len(p) && err != nil) {
			t.Fatalf("offset %d: %x %v", offset, p[:n], err)
		}
	}
	if g.calls != 3 {
		t.Fatalf("guest calls = %d, want 3 (small reads share a block)", g.calls)
	}
	if n, err := r.ReadAt(nil, int64(len(data))); n != 0 || err != nil {
		t.Fatalf("empty read: %d %v", n, err)
	}
	if _, err := r.ReadAt(make([]byte, 1), -1); err == nil {
		t.Fatal("negative offset accepted")
	}
	// Replacing the path between block fills must fail instead of combining files.
	replacement := filepath.Join(root, "replacement")
	if err := os.WriteFile(replacement, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadAt(make([]byte, 1), 0); err == nil {
		t.Fatal("mixed file versions")
	}
}
