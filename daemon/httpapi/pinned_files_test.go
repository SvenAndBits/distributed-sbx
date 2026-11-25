package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This cleanup boundary uses an actual closed descriptor to produce an error;
// no file read, SDK byte stream or cleanup result is replaced with a stub.
type cleanupTestPin struct {
	file  *os.File
	calls int
}

func (p *cleanupTestPin) ResolvedPath() string        { return "/media/must-not-log" }
func (p *cleanupTestPin) DescriptorPath() string      { return p.file.Name() }
func (p *cleanupTestPin) Close(context.Context) error { p.calls++; return p.file.Close() }

func TestPinnedCleanupReportsFailureAndRunsOnce(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "deferred failure", true: "explicit failure"}[explicit], func(t *testing.T) {
			f, err := os.Create(filepath.Join(t.TempDir(), "closed-descriptor"))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			pin := &cleanupTestPin{file: f}
			closePinned := pinnedFileCleanup(t.Context(), pin)
			var logs bytes.Buffer
			s := &Server{Logger: slog.New(slog.NewTextHandler(&logs, nil))}
			if explicit {
				if err := closePinned(); !errors.Is(err, fs.ErrClosed) {
					t.Fatalf("explicit cleanup failure lost: %v", err)
				}
			}
			s.reportPinnedCleanup(closePinned)
			if pin.calls != 1 {
				t.Fatalf("cleanup attempts=%d", pin.calls)
			}
			if !explicit && !strings.Contains(logs.String(), "guest file descriptor cleanup failed") {
				t.Fatal("deferred cleanup failure was hidden")
			}
			if explicit && logs.Len() != 0 {
				t.Fatalf("explicitly handled failure was reported twice: %s", logs.String())
			}
			if strings.Contains(logs.String(), pin.ResolvedPath()) {
				t.Fatal("selected media path appeared in cleanup logs")
			}
		})
	}
}
