//go:build sandboxvm

package smoke

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
)

func stepFileRanges(t *testing.T, s *smoke) {
	const guestPath = "/tmp/range-proof.bin"
	const offset = files.MaxTransfer + 3
	const size = offset + httpapi.FileRangeChunkSize + 17
	const marker = "offset bytes in the guest"
	s.must(t, fmt.Sprintf("truncate -s %d %s; printf '%s' | dd of=%s bs=1 seek=%d conv=notrunc 2>/dev/null", size, guestPath, marker, guestPath, offset))
	// content is the bytes the guest file holds from start to start+length:
	// zeros, with the marker at offset.
	content := func(start, length int64) []byte {
		out := make([]byte, length)
		for i := range out {
			if at := start + int64(i); at >= offset && at < offset+int64(len(marker)) {
				out[i] = marker[at-offset]
			}
		}
		return out
	}

	n := newRestartNode(t, s, s.m)
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := n.ReconcileSandboxes(s.ctx); err != nil {
		t.Fatal(err)
	}
	api := &httpapi.Server{Node: n, Token: "range-proof-token"}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	fetch := func(rangeValue, validator string) ([]byte, http.Header, int) {
		t.Helper()
		query := url.Values{"root": {"/tmp"}, "path": {guestPath}, "topic": {smokeTopic}}
		req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, server.URL+"/files/content?"+query.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer range-proof-token")
		req.Header.Set("Range", rangeValue)
		req.Header.Set("If-Range", validator)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			t.Fatal(err)
		}
		return body, resp.Header, resp.StatusCode
	}
	var validator string
	// Each range is served as its first FileRangeChunkSize bytes at most: the
	// open-ended one is cut to a chunk, the others fit.
	for _, c := range []struct {
		value         string
		start, length int64
	}{
		{fmt.Sprintf("bytes=%d-%d", offset, offset+len(marker)-1), offset, int64(len(marker))},
		{fmt.Sprintf("bytes=%d-", offset), offset, httpapi.FileRangeChunkSize},
		{"bytes=-17", size - 17, 17},
	} {
		guest, headers, status := fetch(c.value, "")
		contentRange := fmt.Sprintf("bytes %d-%d/%d", c.start, c.start+c.length-1, size)
		if status != http.StatusPartialContent || !bytes.Equal(guest, content(c.start, c.length)) ||
			headers.Get("Content-Range") != contentRange || headers.Get("Content-Length") != strconv.FormatInt(c.length, 10) {
			t.Fatalf("range %s: status %d (want %d), Content-Range %q (want %q), headers=%v, %d bytes",
				c.value, status, http.StatusPartialContent, headers.Get("Content-Range"), contentRange, headers, len(guest))
		}
		validator = headers.Get("ETag")
		if validator == "" || headers.Get("Last-Modified") == "" || headers.Get("Accept-Ranges") != "bytes" {
			t.Fatalf("range headers: %v", headers)
		}
	}
	if _, _, status := fetch("bytes=0-1", validator); status != http.StatusPartialContent {
		t.Fatalf("matching If-Range: %d", status)
	}
	if _, _, status := fetch("bytes=0-1", `"old"`); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("stale If-Range: %d", status)
	}
	if _, _, status := fetch("bytes=999999999-", ""); status != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("unsatisfiable range: %d", status)
	}
	reader, info, err := node.NewGuestReaderAt(s.ctx, vm.NewFiles(s.sandbox(t)), "/tmp", guestPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Inode == 0 || info.ModTime.IsZero() {
		t.Fatalf("guest snapshot: %+v", info)
	}
	got := make([]byte, len(marker))
	if _, err := reader.ReadAt(got, offset); err != nil || string(got) != marker {
		t.Fatalf("guest ReaderAt: %q %v", got, err)
	}
	t.Run("details", func(t *testing.T) { stepFileDetails(t, s, n) })
}
