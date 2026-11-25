package oauthgrant

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Claude 2.1.319's _Ir/G9i uses proper-lockfile
// directories, not flock. Both directory names are part of the native protocol.
// Its optional owner record is not required to acquire either directory lock.
const (
	claudeRefreshStale     = 60 * time.Second
	claudeRefreshHeartbeat = 5 * time.Second
)

var errClaudeRefreshBusy = errors.New("native Claude OAuth refresh is already in progress")

type claudeLockDirectory struct {
	path     string
	identity fs.FileInfo
	mtime    time.Time
	seconds  bool
}

type claudeRefreshLock struct {
	mu          sync.Mutex
	dirs        []*claudeLockDirectory
	err         error
	stop        chan struct{}
	done        chan struct{}
	compromised chan struct{}
}

func acquireClaudeRefreshLock(directory string) (*claudeRefreshLock, error) {
	// Caller validation: an unresolved profile must never lock the working directory.
	if directory == "" {
		return nil, errors.New("native Claude secure-storage directory is empty")
	}
	directory, err := filepath.Abs(directory)
	if err != nil {
		return nil, fmt.Errorf("resolve native Claude refresh directory: %w", err)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, fmt.Errorf("create native Claude refresh directory: %w", err)
	}
	real, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, fmt.Errorf("resolve native Claude refresh directory: %w", err)
	}
	lock := &claudeRefreshLock{stop: make(chan struct{}), done: make(chan struct{}), compromised: make(chan struct{})}
	for _, path := range []string{filepath.Join(directory, ".oauth_refresh.lock"), real + ".lock"} {
		dir, err := acquireClaudeLockDirectory(path, true)
		if err != nil {
			for _, held := range lock.dirs {
				err = errors.Join(err, held.remove())
			}
			return nil, err
		}
		lock.dirs = append(lock.dirs, dir)
	}
	go lock.heartbeat()
	return lock, nil
}

func acquireClaudeLockDirectory(path string, reapStale bool) (*claudeLockDirectory, error) {
	if err := os.Mkdir(path, 0o700); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("acquire native Claude refresh lock: %w", err)
		}
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) && reapStale {
			// Native proper-lockfile makes one fresh attempt after a competing
			// holder releases, with stale removal disabled on that attempt.
			return acquireClaudeLockDirectory(path, false)
		}
		if err != nil {
			return nil, fmt.Errorf("inspect native Claude refresh lock: %w", err)
		}
		// Coordination integrity: never delete a file/symlink in place of the
		// native lock directory, or a live holder's current directory.
		if !info.IsDir() || !reapStale || time.Since(info.ModTime()) <= claudeRefreshStale {
			return nil, errClaudeRefreshBusy
		}
		if err := syscall.Rmdir(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("remove stale native Claude refresh lock: %w", err)
		}
		return acquireClaudeLockDirectory(path, false)
	}
	// Match proper-lockfile's precision probe: the next whole second plus 5ms.
	probe := time.UnixMilli(((time.Now().UnixMilli()+999)/1000)*1000 + 5)
	if err := os.Chtimes(path, probe, probe); err != nil {
		return nil, errors.Join(fmt.Errorf("date native Claude refresh lock: %w", err), syscall.Rmdir(path))
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("inspect acquired native Claude refresh lock: %w", err), syscall.Rmdir(path))
	}
	return &claudeLockDirectory{path: path, identity: info, mtime: info.ModTime(), seconds: info.ModTime().UnixMilli()%1000 == 0}, nil
}

func (d *claudeLockDirectory) check() error {
	info, err := os.Lstat(d.path)
	if err != nil {
		return fmt.Errorf("inspect held native Claude refresh lock: %w", err)
	}
	// Coordination integrity: mtime is proper-lockfile's ownership check; the
	// inode check additionally refuses a replacement with the same timestamp.
	if !info.IsDir() || !os.SameFile(info, d.identity) || info.ModTime().UnixMilli() != d.mtime.UnixMilli() {
		return errors.New("native Claude refresh lock was replaced or changed")
	}
	return nil
}

func (d *claudeLockDirectory) remove() error {
	if err := d.check(); err != nil {
		return err
	}
	if err := syscall.Rmdir(d.path); err != nil {
		return fmt.Errorf("release native Claude refresh lock: %w", err)
	}
	return nil
}

func (l *claudeRefreshLock) heartbeat() {
	defer close(l.done)
	ticker := time.NewTicker(claudeRefreshHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			if err := l.renew(); err != nil {
				return
			}
		}
	}
}

func (l *claudeRefreshLock) renew() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Coordination integrity: ownership loss is final even if the directory
	// later happens to regain the same timestamp.
	if l.err != nil {
		return l.err
	}
	for _, dir := range l.dirs {
		if err := dir.check(); err != nil {
			return l.failLocked(err)
		}
		next := time.Now().Truncate(time.Millisecond)
		if dir.seconds {
			next = time.UnixMilli(((next.UnixMilli() + 999) / 1000) * 1000)
		}
		if err := os.Chtimes(dir.path, next, next); err != nil {
			return l.failLocked(fmt.Errorf("renew native Claude refresh lock: %w", err))
		}
		dir.mtime = next
	}
	return nil
}

func (l *claudeRefreshLock) check() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	for _, dir := range l.dirs {
		if err := dir.check(); err != nil {
			return l.failLocked(err)
		}
	}
	return nil
}

// The caller holds mu. Only the first failed observation closes the signal.
func (l *claudeRefreshLock) failLocked(err error) error {
	if l.err == nil {
		l.err = err
		close(l.compromised)
	}
	return l.err
}

func (l *claudeRefreshLock) close() error {
	close(l.stop)
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.err
	for i := len(l.dirs) - 1; i >= 0; i-- {
		err = errors.Join(err, l.dirs[i].remove())
	}
	return err
}
