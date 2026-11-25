// Package retention deletes a node's per-sandbox diagnostic files once they are
// older than the retention period.
//
// The files live under one root, one directory per sandbox. A sandbox that is
// still in use, or whose directory changed within MaxAge, keeps the files it
// writes to whatever their age; every other file is deleted once its last
// write is older than MaxAge, and the directory of a sandbox that is gone once
// it is empty and had not changed for MaxAge.
package retention

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// MaxAge is how long a diagnostic file is kept after its last write.
const MaxAge = 24 * time.Hour

// Every is how often a node sweeps.
const Every = 10 * time.Minute

// Sweeper deletes expired files under Root/<sandbox>/.
type Sweeper struct {
	// Root holds one directory per sandbox. Nothing outside it is touched.
	Root string
	// MaxAge is the retention period, measured from a file's modification time.
	MaxAge time.Duration
	// Active names the sandboxes whose directories are in use now. A sweep
	// whose Active fails deletes nothing.
	Active func(ctx context.Context) (map[string]bool, error)
	// Current reports whether a file, by name, is one a sandbox writes to or
	// holds while it is in use, as opposed to a rotated archive. The current
	// files of an active sandbox, and of a directory changed within MaxAge,
	// are kept whatever their age.
	Current func(name string) bool
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Run sweeps at once and then every interval until ctx ends. A failed sweep is
// logged and retried at the next interval.
func (s Sweeper) Run(ctx context.Context, interval time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := s.Sweep(ctx); err != nil {
			log.Warn("sweeping expired sandbox files", "root", s.Root, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sweep deletes every expired file under Root and every directory of an
// inactive sandbox that is left empty and had not changed within MaxAge. It
// continues past a file it cannot delete and reports every failure.
func (s Sweeper) Sweep(ctx context.Context) error {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		// Caller validation: the sweeper does not create its root. A root its
		// owner has not made yet holds nothing to delete.
		return nil
	}
	if err != nil {
		return fmt.Errorf("list %s: %w", s.Root, err)
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	cutoff := now().Add(-s.MaxAge)
	active, err := s.Active(ctx)
	if err != nil {
		return fmt.Errorf("list the sandboxes in use: %w", err)
	}

	var failures []error
	for _, entry := range entries {
		// Only per-sandbox directories are this sweeper's; anything else under
		// the root was put there by someone else.
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(s.Root, entry.Name())
		if err := s.sweepDir(dir, active[entry.Name()], cutoff); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s Sweeper) sweepDir(dir string, active bool, cutoff time.Time) error {
	// Read before the deletions below change it: the directory's own
	// modification time is its newest entry's creation, rename or removal.
	self, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dir, err)
	}
	// A directory changed within the period may be one its owner has just
	// created or reused for a sandbox that does not exist yet, and so is not
	// active: its current files are the ones that sandbox is opening.
	recent := !self.ModTime().Before(cutoff)
	files, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list %s: %w", dir, err)
	}
	var failures []error
	left := 0
	for _, file := range files {
		// Only regular files are aged: a subdirectory or a link inside a
		// sandbox's directory is not this sweeper's to follow or remove, and
		// keeps the directory.
		if !file.Type().IsRegular() || ((active || recent) && s.Current(file.Name())) {
			left++
			continue
		}
		info, err := file.Info()
		if errors.Is(err, fs.ErrNotExist) {
			// A rotation renamed it between the listing and this look.
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("inspect %s: %w", filepath.Join(dir, file.Name()), err))
			left++
			continue
		}
		if !info.ModTime().Before(cutoff) {
			left++
			continue
		}
		if err := os.Remove(filepath.Join(dir, file.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failures = append(failures, fmt.Errorf("delete expired %s: %w", filepath.Join(dir, file.Name()), err))
			left++
		}
	}
	// An empty directory that changed within the period is kept, for the
	// same reason.
	if left == 0 && !active && !recent {
		// Remove, not RemoveAll: a file created since the listing keeps the
		// directory, and the next sweep looks at it again.
		if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrExist) {
			failures = append(failures, fmt.Errorf("delete %s: %w", dir, err))
		}
	}
	return errors.Join(failures...)
}
