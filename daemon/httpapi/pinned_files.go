package httpapi

import (
	"context"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
)

// pinnedFileCleanup lets success paths close before sending headers while the
// deferred error paths still release the same operation-owned descriptor once.
func pinnedFileCleanup(ctx context.Context, pinned files.PinnedPath) func() error {
	attempted := false
	return func() error {
		if attempted {
			return nil
		}
		attempted = true
		return pinned.Close(ctx)
	}
}

func (s *Server) reportPinnedCleanup(closePinned func() error) {
	if err := closePinned(); err != nil {
		// Only fixed operation names and SDK cleanup diagnostics are logged.
		// Neither the caller's URL nor the selected file path is included.
		s.log().Error("guest file descriptor cleanup failed", "err", err)
	}
}
