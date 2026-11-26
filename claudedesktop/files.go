package claudedesktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// writeAtomic replaces path with data through a temporary file in the same
// directory and a rename, so a reader sees the old or the new file, never a
// part of one.
func writeAtomic(path string, data []byte, mode fs.FileMode) error {
	temp, err := stageFile(path, data, mode)
	if err != nil {
		return err
	}
	return commitFile(temp, path)
}

// stageFile writes data with mode into a synced temporary file next to path
// and answers its name. commitFile renames it over path; os.Remove discards
// it.
func stageFile(path string, data []byte, mode fs.FileMode) (string, error) {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	name := temp.Name()
	fail := func(err error) (string, error) {
		_ = temp.Close()
		_ = os.Remove(name) // the write failed; the partial file is of no use
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := temp.Write(data); err != nil {
		return fail(err)
	}
	if err := temp.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := temp.Sync(); err != nil {
		return fail(err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(name) // as above
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	return name, nil
}

// commitFile renames the staged file temp over path.
func commitFile(temp, path string) error {
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp) // the rename failed; the staged file stays unused
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// writeIfChanged writes data unless path already holds exactly it.
func writeIfChanged(path string, data []byte, mode fs.FileMode) (bool, error) {
	current, err := os.ReadFile(path)
	if err == nil && string(current) == string(data) {
		return false, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return true, writeAtomic(path, data, mode)
}

// readJSON decodes path into target; a missing file reports fs.ErrNotExist.
func readJSON(path string, target any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// writeJSON writes value to path atomically at 0600.
func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	return writeAtomic(path, append(data, '\n'), 0o600)
}

// withStateLock runs do while holding an exclusive lock on the state
// directory's lock file. Several connect processes update known_hosts and the
// user cache at once, and sync's writes must not interleave with a logout
// (Logout). It does not create the state directory: a missing one, which
// only logout removes, reports fs.ErrNotExist.
func withStateLock(paths Paths, do func() error) error {
	file, err := os.OpenFile(paths.lock(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", paths.lock(), err)
	}
	defer func() { _ = file.Close() }() // closing releases the lock
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", paths.lock(), err)
	}
	return do()
}
