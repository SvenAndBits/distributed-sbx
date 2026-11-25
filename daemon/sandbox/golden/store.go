// Package golden owns project Docker templates and durable builder ownership.
// Callers stop and delete builder VMs before acknowledging disk cleanup.
package golden

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// Golden describes an installed disk. An entry with an empty ID records only a
// failed attempt; Current returns that entry with a nil source descriptor.
type Golden struct {
	ID             string    `json:"id"`
	Refs           []string  `json:"refs"`
	BuiltAt        time.Time `json:"builtAt"`
	SizeBytes      int64     `json:"sizeBytes"`
	AllocatedBytes int64     `json:"allocatedBytes"`
	Skipped        []string  `json:"skipped"`
	FailedRefs     []string  `json:"failedRefs"`
}

type entry struct {
	Hash      string `json:"hash"`
	ProjectID int64  `json:"projectId"`
	Golden
}

type manifest struct {
	Version int              `json:"version"`
	Entries map[string]entry `json:"entries"`
}

type Store struct{ directory string }

// KeyHash maps long builder keys to bounded directory and VM name components.
func KeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:12])
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16 && hex.EncodeToString(b) == id
}

// Open creates a new store or validates an existing manifest. It never recovers
// builder disks implicitly: they may still be attached to a running VM.
func Open(directory string) (*Store, error) {
	path, err := filepath.Abs(directory)
	if err != nil {
		return nil, fmt.Errorf("resolve golden directory: %w", err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, fmt.Errorf("create golden directory: %w", err)
	}
	if err := directoryOnly(path); err != nil {
		return nil, err
	}
	s := &Store{directory: path}
	err = s.locked(func(*manifest) error { return nil })
	return s, err
}

func directoryOnly(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect golden directory %s: %w", path, err)
	}
	// Disk integrity: do not follow a redirected store or project directory.
	if !info.IsDir() {
		return fmt.Errorf("golden directory %s is not a directory", path)
	}
	return nil
}

func regular(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect golden file %s: %w", path, err)
	}
	// Disk integrity: artifacts and ownership records must not redirect I/O.
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("golden file %s is not a regular file", path)
	}
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return nil, fmt.Errorf("inspect golden file links %s: %w", path, err)
	}
	// Disk integrity: another hard link could mutate an installed template.
	if stat.Nlink != 1 {
		return nil, fmt.Errorf("golden file %s has multiple hard links", path)
	}
	return info, nil
}

func readJSON[T manifest | Build](path string, target *T) error {
	if _, err := regular(path); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read golden record %s: %w", path, err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	var trailing json.RawMessage
	if err := d.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("unexpected trailing data in %s", path)
	}
	return nil
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open golden directory for sync %s: %w", path, err)
	}
	return errors.Join(f.Sync(), f.Close())
}

func writeJSON[T manifest | Build](path string, value *T) error {
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode golden record %s: %w", path, err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".next-")
	if err != nil {
		return fmt.Errorf("create golden record candidate %s: %w", path, err)
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("publish golden record %s: %w", path, err)
	}
	return syncDir(filepath.Dir(path))
}

func (s *Store) locked(fn func(*manifest) error) (result error) {
	fd, err := unix.Open(filepath.Join(s.directory, "lock"), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open golden lock: %w", err)
	}
	f := os.NewFile(uintptr(fd), "golden lock")
	defer func() { result = errors.Join(result, f.Close()) }()
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock golden store: %w", err)
	}
	defer func() { result = errors.Join(result, unix.Flock(fd, unix.LOCK_UN)) }()
	m := &manifest{}
	err = readJSON(s.manifestPath(), m)
	if errors.Is(err, os.ErrNotExist) {
		files, listErr := os.ReadDir(s.directory)
		if listErr != nil {
			return fmt.Errorf("inventory new golden store: %w", listErr)
		}
		for _, file := range files {
			// Disk integrity: a missing manifest cannot erase existing ownership.
			if file.Name() != "lock" {
				return errors.New("golden manifest missing from nonempty store")
			}
		}
		m = &manifest{Version: 1, Entries: map[string]entry{}}
		err = writeJSON(s.manifestPath(), m)
	}
	if err != nil {
		return fmt.Errorf("load golden manifest: %w", err)
	}
	// Disk integrity: unknown formats and invalid paths must fail before mutation.
	if m.Version != 1 || m.Entries == nil {
		return errors.New("invalid golden manifest version or entries")
	}
	for key, e := range m.Entries {
		if e.Hash != KeyHash(key) || e.ProjectID < 0 || (e.ID != "" && !validID(e.ID)) {
			return fmt.Errorf("invalid golden manifest entry for %q", key)
		}
		if e.ID != "" {
			if err := directoryOnly(s.projectDir(key)); err != nil {
				return err
			}
			info, err := regular(s.diskPath(key, e.ID))
			if err != nil {
				return fmt.Errorf("expected golden disk for %q: %w", key, err)
			}
			if info.Size() != e.SizeBytes {
				return fmt.Errorf("golden disk size mismatch for %q", key)
			}
		}
	}
	return fn(m)
}

func (s *Store) manifestPath() string         { return filepath.Join(s.directory, "manifest.json") }
func (s *Store) projectDir(key string) string { return filepath.Join(s.directory, KeyHash(key)) }
func (s *Store) diskPath(key, id string) string {
	return filepath.Join(s.projectDir(key), id+".ext4")
}

// Current opens the source under the manifest lock. The caller closes it; an
// install or removal may unlink its path without invalidating the descriptor.
// A missing key returns (nil, nil, nil); an expected but missing disk is an error.
func (s *Store) Current(key string) (g *Golden, source *os.File, err error) {
	err = s.locked(func(m *manifest) error {
		e, ok := m.Entries[key]
		if !ok { // Caller lookup: absence is a cache miss, not lost disk data.
			return nil
		}
		copy := e.Golden
		g = &copy
		if e.ID == "" { // Failure-only entries have no installed source disk.
			return nil
		}
		var openErr error
		source, openErr = os.Open(s.diskPath(key, e.ID))
		if openErr != nil {
			return fmt.Errorf("open golden disk for %q: %w", key, openErr)
		}
		return nil
	})
	return
}

// Install publishes an offline disk from this key's build directory. Its ID is
// the durable build ID, also used by the builder's guest golden.json marker.
func (s *Store) Install(key, partialPath string, refs, skipped []string) error {
	return s.locked(func(m *manifest) error {
		b, err := s.loadBuild(key)
		if err != nil {
			return err
		}
		if err := directoryOnly(b.Directory); err != nil {
			return err
		}
		absolute, err := filepath.Abs(partialPath)
		if err != nil {
			return fmt.Errorf("resolve golden partial: %w", err)
		}
		// Caller validation: only this build's offline output can be installed.
		if filepath.Dir(absolute) != b.Directory {
			return errors.New("golden partial must be in the build directory")
		}
		info, err := regular(absolute)
		if err != nil {
			return err
		}
		f, err := os.Open(absolute)
		if err != nil {
			return fmt.Errorf("open golden partial %s: %w", absolute, err)
		}
		err = errors.Join(f.Sync(), f.Close())
		if err != nil {
			return err
		}
		var stat unix.Stat_t
		if err := unix.Stat(absolute, &stat); err != nil {
			return fmt.Errorf("inspect golden partial allocation: %w", err)
		}
		previous := m.Entries[key]
		target := s.diskPath(key, b.ID)
		// Disk integrity: one build can be installed only once.
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("golden install target already exists or cannot be inspected: %s", target)
		}
		if err := os.Rename(absolute, target); err != nil {
			return fmt.Errorf("publish golden disk %s: %w", target, err)
		}
		if err := errors.Join(syncDir(b.Directory), syncDir(s.projectDir(key))); err != nil {
			return err
		}
		m.Entries[key] = entry{Hash: KeyHash(key), ProjectID: previous.ProjectID, Golden: Golden{
			ID: b.ID, Refs: slices.Clone(refs), Skipped: slices.Clone(skipped),
			BuiltAt: time.Now().UTC(), SizeBytes: info.Size(), AllocatedBytes: stat.Blocks * 512,
		}}
		if err := writeJSON(s.manifestPath(), m); err != nil {
			return err
		}
		if previous.ID != "" { // Published-away disks are safe to unlink; readers hold descriptors.
			return errors.Join(os.Remove(s.diskPath(key, previous.ID)), syncDir(s.projectDir(key)))
		}
		return nil
	})
}

// BindProject records cache ownership independently of a repository's mutable
// name. It stores no source authority or desired configuration.
func (s *Store) BindProject(key string, projectID int64) error {
	// Caller validation: ownership requires a complete local project identity.
	if key == "" || projectID <= 0 {
		return errors.New("golden ownership requires a key and positive project ID")
	}
	return s.locked(func(m *manifest) error {
		e := m.Entries[key]
		// Disk integrity: another hub project cannot adopt an existing cache key.
		if e.ProjectID != 0 && e.ProjectID != projectID {
			return fmt.Errorf("golden key %q belongs to project %d", key, e.ProjectID)
		}
		e.Hash = KeyHash(key)
		e.ProjectID = projectID
		m.Entries[key] = e
		return writeJSON(s.manifestPath(), m)
	})
}

// RemoveProject unpublishes every key owned by this project, including names
// retained across repository renames. Open clone sources remain valid. Builder
// disks stay owned until the caller confirms runtime cleanup with FinishBuild.
func (s *Store) RemoveProject(projectID int64) error {
	// Caller validation: zero cannot select entries not bound to a hub project.
	if projectID <= 0 {
		return errors.New("golden removal requires a positive project ID")
	}
	return s.locked(func(m *manifest) error {
		removed := map[string]entry{}
		for key, e := range m.Entries {
			if e.ProjectID == projectID {
				removed[key] = e
				delete(m.Entries, key)
			}
		}
		if err := writeJSON(s.manifestPath(), m); err != nil {
			return err
		}
		var result error
		for key, e := range removed {
			if e.ID != "" { // Ownership-only and failure-only entries have no installed disk.
				result = errors.Join(result, os.Remove(s.diskPath(key, e.ID)), syncDir(s.projectDir(key)))
			}
		}
		return result
	})
}

func (s *Store) RecordFailure(key string, refs []string) error {
	return s.locked(func(m *manifest) error {
		e := m.Entries[key]
		e.Hash = KeyHash(key)
		e.FailedRefs = slices.Clone(refs)
		m.Entries[key] = e
		return writeJSON(s.manifestPath(), m)
	})
}

// Remove unpublishes the cache, but never removes a builder's attached disks.
// The caller cancels and stops any build before FinishBuild.
func (s *Store) Remove(key string) error {
	return s.locked(func(m *manifest) error {
		e := m.Entries[key]
		delete(m.Entries, key)
		if err := writeJSON(s.manifestPath(), m); err != nil {
			return err
		}
		if e.ID != "" { // Failure-only entries have no disk to unlink.
			return errors.Join(os.Remove(s.diskPath(key, e.ID)), syncDir(s.projectDir(key)))
		}
		return nil
	})
}
