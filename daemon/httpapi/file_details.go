package httpapi

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/filedetails"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// fileDetails computes fresh metadata without a whole-file transfer or node cache.
// GET /files/details?root=&path=&topic=&cap=
// The hub supplies its configured cap. The parser reads the pinned guest
// descriptor. Size is returned before any content fetch.
func (s *Server) fileDetails(w http.ResponseWriter, r *http.Request) {
	guest, root, path, ok := s.fileArgs(w, r)
	if !ok {
		return
	}
	capBytes, err := strconv.ParseInt(r.URL.Query().Get("cap"), 10, 64)
	// Caller validation: a preview cap must be positive, not an unbounded read.
	if err != nil || capBytes <= 0 {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("cap must be a positive byte count"))
		return
	}
	ctx := r.Context()
	resolved, err := guest.ResolvePath(ctx, root, path)
	if err != nil {
		s.failFrom(w, err)
		return
	}
	pinned, err := guest.PinPath(ctx, "/", resolved)
	if err != nil {
		s.failFrom(w, err)
		return
	}
	closePinned := pinnedFileCleanup(ctx, pinned)
	defer s.reportPinnedCleanup(closePinned)
	reader, info, err := node.NewGuestReaderAt(ctx, guest, "/", pinned.DescriptorPath())
	if err != nil {
		s.failFrom(w, err)
		return
	}
	details, err := filedetails.Parse(reader, info.Size, path, capBytes)
	if err != nil {
		s.failFrom(w, err)
		return
	}
	// Resource integrity: a successful details answer must not hide a failed
	// descriptor release. Error paths report any deferred cleanup failure.
	if err := closePinned(); err != nil {
		s.failFrom(w, err)
		return
	}
	s.respond(w, http.StatusOK, protocol.NodeFileDetails{Size: info.Size, Details: details})
}
