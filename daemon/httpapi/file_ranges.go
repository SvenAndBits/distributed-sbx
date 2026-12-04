package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// FileRangeChunkSize keeps each node response below the tunnel's 1 MiB backlog,
// including when a paused player's reader stops draining the stream.
const FileRangeChunkSize = 512 << 10

// serveFileRange is shared by host and guest offset readers. It returns false
// when Range should be ignored; the caller then uses its ordinary capped whole
// read. open must read the same stat snapshot described by info, at the supplied
// offset and length. stat revalidates that same open file (not a reopened path)
// after reading and before closing the reader or sending headers. Guest readers
// supply their equivalent metadata operation through the same hook.
func (s *Server) serveFileRange(w http.ResponseWriter, r *http.Request, info files.RangeInfo,
	path string, open func(offset, length int64) (io.ReadCloser, error),
	stat func() (files.RangeInfo, error),
) bool {
	// Range applies only to GET; other methods use their ordinary response.
	if r.Method != http.MethodGet || r.Header.Get("Range") == "" {
		return false
	}
	// A failed validator requires the full current representation, never new
	// bytes appended to a client's previous version.
	if value := r.Header.Get("If-Range"); value != "" && !matchesFileRange(value, info) {
		return false
	}
	offset, length, err := firstFileRange(r.Header.Get("Range"), info.Size)
	if err != nil {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", info.Size))
		s.fail(w, http.StatusRequestedRangeNotSatisfiable, err)
		return true
	}
	f, err := open(offset, length)
	if err != nil {
		s.failFrom(w, err)
		return true
	}
	content := make([]byte, length)
	_, err = io.ReadFull(f, content)
	var current files.RangeInfo
	if err == nil {
		current, err = stat()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	// A shrinking file or failed guest stream must not produce a successful
	// partial body with headers claiming a complete chunk.
	if err != nil {
		s.failFrom(w, fmt.Errorf("read range %q: %w", path, err))
		return true
	}
	// An in-place writer can change bytes after the initial metadata and
	// If-Range check. Never attach that snapshot's validator to changed bytes.
	if current.Inode != info.Inode || current.Size != info.Size ||
		!current.ModTime.Equal(info.ModTime) || current.Token != info.Token {
		s.fail(w, http.StatusConflict, fmt.Errorf("file %q changed while reading range", path))
		return true
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, info.Size))
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	// A middle chunk has no file signature. hubd selects safe inline types from
	// file details, rather than interpreting a sniff of arbitrary offset bytes.
	w.Header().Set("Content-Type", "application/octet-stream")
	if info.Token != "" {
		w.Header().Set("ETag", quotedToken(info.Token))
	}
	if !info.ModTime.IsZero() {
		w.Header().Set("Last-Modified", info.ModTime.UTC().Format(http.TimeFormat))
	}
	w.WriteHeader(http.StatusPartialContent)
	if _, err := w.Write(content); err != nil {
		s.log().Debug("serving a file range failed mid-body", "path", path, "err", err)
	}
	return true
}

func matchesFileRange(value string, info files.RangeInfo) bool {
	// No timestamp means a guest cannot provide a reliable version.
	// Weak validators never satisfy If-Range.
	if info.Token == "" || info.ModTime.IsZero() || strings.HasPrefix(value, "W/") {
		return false
	}
	if strings.HasPrefix(value, `"`) {
		return value == quotedToken(info.Token)
	}
	// HTTP dates discard nanoseconds, so same-second edits cannot be detected.
	// The node cannot establish a strong date validator (RFC 9110 8.8.2.2 and
	// 13.1.5); date If-Range therefore requires the ordinary whole-read response.
	return false
}

func firstFileRange(value string, size int64) (offset, length int64, err error) {
	invalid := func() (int64, int64, error) {
		return 0, 0, fmt.Errorf("range must name a byte range within the file's %d bytes", size)
	}
	// Caller validation: this route supports byte ranges only and intentionally
	// serves the first member instead of multipart responses.
	if !strings.HasPrefix(value, "bytes=") || size == 0 {
		return invalid()
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(value, "bytes="), ",")
	start, end, ok := strings.Cut(strings.TrimSpace(first), "-")
	if !ok {
		return invalid()
	}
	if start == "" {
		// Caller validation: byte positions use decimal digits, not signed numbers.
		if strings.Trim(end, "0123456789") != "" {
			return invalid()
		}
		suffix, parseErr := strconv.ParseInt(end, 10, 64)
		// Caller validation: suffix lengths must be positive integers.
		if parseErr != nil || suffix <= 0 {
			return invalid()
		}
		length = min(suffix, size)
		offset = size - length
	} else {
		// Caller validation: byte positions use decimal digits, not signed numbers.
		if strings.Trim(start, "0123456789") != "" || strings.Trim(end, "0123456789") != "" {
			return invalid()
		}
		var parseErr error
		offset, parseErr = strconv.ParseInt(start, 10, 64)
		// Caller validation: a range cannot start outside this representation.
		if parseErr != nil || offset < 0 || offset >= size {
			return invalid()
		}
		last := size - 1
		if end != "" {
			last, parseErr = strconv.ParseInt(end, 10, 64)
			// Caller validation: inverted or malformed byte positions are refused.
			if parseErr != nil || last < offset {
				return invalid()
			}
			last = min(last, size-1)
		}
		length = last - offset + 1
	}
	return offset, min(length, int64(FileRangeChunkSize)), nil
}
