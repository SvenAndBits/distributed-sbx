package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// statHeld reads range metadata from the held descriptor, as a guest pinned
// descriptor answers it: a replacement at the path cannot name another inode.
func statHeld(f *os.File) (files.RangeInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return files.RangeInfo{}, err
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	return files.RangeInfo{
		Inode: inode, Size: info.Size(), ModTime: info.ModTime(),
		Token: files.RangeToken(inode, info.Size(), info.ModTime()),
	}, nil
}

func TestFileRangeRejectsChangedOpenSnapshot(t *testing.T) {
	for _, change := range []string{"before read", "after read", "size"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "content")
			f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			if _, err := f.WriteString("original"); err != nil {
				t.Fatal(err)
			}
			stamp := time.Unix(1_700_000_000, 123_456_789)
			if err := os.Chtimes(path, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			info, err := statHeld(f)
			if err != nil {
				t.Fatal(err)
			}
			// Replacing the pathname must not redirect post-read validation to
			// another inode. Both mutation and validation below use the held fd.
			if err := os.Rename(path, filepath.Join(root, "held")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("unrelated"), 0o600); err != nil {
				t.Fatal(err)
			}
			mutate := func() error {
				if change == "size" {
					return f.Truncate(info.Size + 1)
				}
				_, err := f.WriteAt([]byte("modified"), 0)
				return err
			}
			api := &Server{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				api.serveFileRange(w, r, info, path, func(offset, length int64) (io.ReadCloser, error) {
					if change != "after read" {
						if err := mutate(); err != nil {
							return nil, err
						}
					}
					return io.NopCloser(io.NewSectionReader(f, offset, length)), nil
				}, func() (files.RangeInfo, error) {
					if change == "after read" {
						if err := mutate(); err != nil {
							return files.RangeInfo{}, err
						}
					}
					return statHeld(f)
				})
			}))
			defer server.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Range", "bytes=0-3")
			req.Header.Set("If-Range", quotedToken(info.Token))
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "changed while reading range") {
				t.Fatalf("changed snapshot = %d %q", resp.StatusCode, body)
			}
			if resp.Header.Get("ETag") != "" || resp.Header.Get("Content-Range") != "" {
				t.Fatalf("changed snapshot carried range headers: %v", resp.Header)
			}
		})
	}
}
