package httpapi_test

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
)

func TestFileRanges(t *testing.T) {
	server, topic := guestFilesAPI(t, nodetest.DiskFiles{})
	root := t.TempDir()
	path := filepath.Join(root, "movie.bin")
	content := "0123456789abcdefghijklmnopqrstuvwxyz"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2026, 11, 6, 12, 0, 0, 123456789, time.UTC)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
	fetch := func(rangeValue, ifRange string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			server.URL+fileURL("/files/content", root, path, "topic", topic), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Range", rangeValue)
		req.Header.Set("If-Range", ifRange)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(body)
	}
	resp, body := fetch("bytes=2-5", "")
	if resp.StatusCode != http.StatusPartialContent || body != "2345" {
		t.Fatalf("range = %d %q", resp.StatusCode, body)
	}
	etag := resp.Header.Get("ETag")
	lastModified := resp.Header.Get("Last-Modified")
	for name, want := range map[string]string{
		"Content-Range": "bytes 2-5/36", "Content-Length": "4", "Accept-Ranges": "bytes",
		"Last-Modified": modified.Format(http.TimeFormat),
	} {
		if got := resp.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !strings.HasPrefix(etag, `"stat-`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("range ETag = %q", etag)
	}
	for _, tc := range []struct {
		name, value, validator, want string
		status                       int
	}{
		{"strong", "bytes=2-5", etag, "2345", 206},
		{"date", "bytes=2-5", lastModified, content, 200},
		{"weak", "bytes=2-5", "W/" + etag, content, 200},
		{"stale", "bytes=2-5", `"stale"`, content, 200},
		{"old date", "bytes=2-5", modified.Add(-time.Second).Format(http.TimeFormat), content, 200},
		{"future date", "bytes=2-5", modified.Add(time.Second).Format(http.TimeFormat), content, 200},
		{"invalid date", "bytes=2-5", "yesterday", content, 200},
		{"multiple", "bytes=2-5,9-10", "", "2345", 206},
		{"first out of bounds", "bytes=36-,0-1", "", "", 416},
		{"suffix", "bytes=-3", "", "xyz", 206},
		{"suffix past start", "bytes=-99", "", content, 206},
		{"end past EOF", "bytes=34-99", "", "yz", 206},
		{"open", "bytes=34-", "", "yz", 206},
		{"inverted", "bytes=5-2", "", "", 416},
		{"zero suffix", "bytes=-0", "", "", 416},
		{"malformed", "bytes=abc-9", "", "", 416},
		{"signed start", "bytes=+1-9", "", "", 416},
		{"signed end", "bytes=1-+9", "", "", 416},
		{"overflow", "bytes=0-999999999999999999999", "", "", 416},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := fetch(tc.value, tc.validator)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.status, body)
			}
			if tc.status == 416 {
				if got := resp.Header.Get("Content-Range"); got != "bytes */36" {
					t.Errorf("Content-Range = %q", got)
				}
				return
			}
			if body != tc.want {
				t.Errorf("body = %q, want %q", body, tc.want)
			}
			if tc.status == 200 && resp.Header.Get("ETag") != `"`+files.ContentToken([]byte(content))+`"` {
				t.Errorf("whole read ETag = %q", resp.Header.Get("ETag"))
			}
		})
	}
	// Nanosecond changes must invalidate ranges even within one HTTP-date second.
	content = strings.ToUpper(content)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified.Add(time.Nanosecond)); err != nil {
		t.Fatal(err)
	}
	resp, _ = fetch("bytes=0-1", "")
	if resp.Header.Get("ETag") == etag {
		t.Fatal("ETag did not change with nanosecond mtime")
	}
	resp, body = fetch("bytes=0-1", lastModified)
	if resp.StatusCode != http.StatusOK || body != content {
		t.Fatalf("same-second modification with old date = %d %q", resp.StatusCode, body)
	}
	// Sparse storage proves ranged reads bypass the whole-read cap without a
	// committed large fixture. Distinct bytes beyond the cap prove the offset.
	size := int64(files.MaxTransfer + httpapi.FileRangeChunkSize + 8)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("range!"), files.MaxTransfer+1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	resp, body = fetch(fmt.Sprintf("bytes=%d-%d", files.MaxTransfer+1, files.MaxTransfer+6), "")
	if resp.StatusCode != 206 || body != "range!" || resp.Header.Get("Content-Range") !=
		fmt.Sprintf("bytes %d-%d/%d", files.MaxTransfer+1, files.MaxTransfer+6, size) {
		t.Fatalf("large file range = %d %q %v", resp.StatusCode, body, resp.Header)
	}
	resp, body = fetch("bytes=0-", "")
	if resp.StatusCode != 206 || len(body) != httpapi.FileRangeChunkSize {
		t.Fatalf("open range = %d, %d bytes", resp.StatusCode, len(body))
	}
	resp, body = fetch(fmt.Sprintf("bytes=0-%d", size-1), "")
	if resp.StatusCode != 206 || len(body) != httpapi.FileRangeChunkSize {
		t.Fatalf("long explicit range = %d, %d bytes", resp.StatusCode, len(body))
	}
	for _, validator := range []string{"", `"stale"`} {
		rangeValue := ""
		if validator != "" {
			rangeValue = "bytes=0-1"
		}
		resp, body = fetch(rangeValue, validator)
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("over-cap whole read = %d: %s", resp.StatusCode, body)
		}
	}
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	resp, _ = fetch("bytes=0-", "")
	if resp.StatusCode != 416 || resp.Header.Get("Content-Range") != "bytes */0" {
		t.Errorf("empty range = %d %v", resp.StatusCode, resp.Header)
	}
}
