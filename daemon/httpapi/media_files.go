package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// mediaFileContent serves one bounded range from the pinned descriptor that
// supplies the bytes. GET /files/media-content accepts the ordinary
// root/path/topic selectors, Range and strong If-Range. It never
// falls back to the ordinary whole-file read.
func (s *Server) mediaFileContent(w http.ResponseWriter, r *http.Request) {
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	pinned, err := guest.PinPath(ctx, root, path)
	if err != nil {
		s.failFrom(w, err)
		return
	}
	closePinned := pinnedFileCleanup(ctx, pinned)
	defer s.reportPinnedCleanup(closePinned)
	at := pinned.DescriptorPath()
	info, err := guest.StatRange(ctx, "/", at)
	if err != nil {
		s.failFrom(w, err)
		return
	}
	if s.serveFileRange(w, r, info, path, func(offset, length int64) (io.ReadCloser, error) {
		return guest.OpenRange(ctx, "/", at, offset, length)
	}, func() (files.RangeInfo, error) {
		current, err := guest.StatRange(ctx, "/", at)
		return current, errors.Join(err, closePinned())
	}) {
		return
	}
	// Version integrity: hubd must abort rather than append a whole new file
	// when a pinned chunk's If-Range no longer matches, or Range is missing.
	s.fail(w, http.StatusPreconditionFailed, fmt.Errorf("media content requires a byte range with a matching file version"))
}
