package golden

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Build is persisted before a caller creates the VM. Directory holds all builder
// disks, including the output partial. ID must also be written to golden.json.
type Build struct {
	Key       string `json:"key"`
	ID        string `json:"id"`
	VMName    string `json:"vmName"`
	Directory string `json:"-"`
}

func (s *Store) buildPath(key string) string {
	return filepath.Join(s.projectDir(key), "build.json")
}

func (s *Store) loadBuild(key string) (*Build, error) {
	if err := directoryOnly(s.projectDir(key)); err != nil {
		return nil, err
	}
	b := &Build{}
	if err := readJSON(s.buildPath(key), b); err != nil {
		return nil, err
	}
	// Disk integrity: recovery names and cleanup paths come only from our layout.
	if b.Key != key || !validID(b.ID) || b.VMName != "distributed-golden-"+KeyHash(key)+"-"+b.ID {
		return nil, fmt.Errorf("invalid golden build record for %q", key)
	}
	b.Directory = filepath.Join(s.projectDir(key), "build")
	return b, nil
}

// BeginBuild durably records ownership before returning. Only after it succeeds
// may the caller create the named VM. A previous build must be recovered first.
func (s *Store) BeginBuild(key string) (build *Build, err error) {
	err = s.locked(func(*manifest) error {
		project := s.projectDir(key)
		if err := os.MkdirAll(project, 0o700); err != nil {
			return fmt.Errorf("create golden project directory: %w", err)
		}
		if err := directoryOnly(project); err != nil {
			return err
		}
		// Caller validation: never overwrite recovery ownership of an existing VM.
		if _, err := os.Lstat(s.buildPath(key)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("golden build already recorded or inaccessible for %q", key)
		}
		dir := filepath.Join(project, "build")
		// Disk integrity: orphan disks must be swept before starting a new build.
		if err := os.Mkdir(dir, 0o700); err != nil {
			return fmt.Errorf("create golden build directory: %w", err)
		}
		id := newID()
		b := &Build{Key: key, ID: id, VMName: "distributed-golden-" + KeyHash(key) + "-" + id, Directory: dir}
		if err := writeJSON(s.buildPath(key), b); err != nil {
			return err
		}
		if err := syncDir(s.directory); err != nil {
			return err
		}
		build = b
		return nil
	})
	return
}

// Recover returns durable VM ownership without removing any builder disks.
// Stop AND delete each VM (including its root snapshot), release its image holder,
// then call FinishBuild. A failed runtime cleanup must leave the record intact.
// Unrecorded partials and obsolete published files can then be removed by Sweep.
func (s *Store) Recover() (builds []Build, err error) {
	err = s.locked(func(*manifest) error {
		var scanErr error
		builds, scanErr = s.builds()
		return scanErr
	})
	return
}

func (s *Store) builds() ([]Build, error) {
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return nil, fmt.Errorf("inventory golden builds: %w", err)
	}
	var builds []Build
	for _, e := range entries {
		if !e.IsDir() {
			continue
		} // Only project directories can hold build records.
		path := filepath.Join(s.directory, e.Name(), "build.json")
		var record Build
		if err := readJSON(path, &record); errors.Is(err, os.ErrNotExist) {
			continue // No durable VM ownership; Sweep can remove orphan partials.
		} else if err != nil {
			return nil, err
		}
		if KeyHash(record.Key) != e.Name() {
			return nil, fmt.Errorf("golden build directory mismatch: %s", path)
		}
		b, err := s.loadBuild(record.Key)
		if err != nil {
			return nil, err
		}
		builds = append(builds, *b)
	}
	return builds, nil
}

// FinishBuild acknowledges that runtime stop/delete has completed. It removes
// only the matching build, never a later build's disks. Safe to repeat after a
// crash during cleanup: the ownership record is removed last.
func (s *Store) FinishBuild(build Build) error {
	return s.locked(func(*manifest) error {
		var recorded Build
		err := readJSON(s.buildPath(build.Key), &recorded)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		} // Already acknowledged.
		if err != nil {
			return err
		}
		// Caller validation: an old completion cannot delete a newer builder.
		if !validID(build.ID) || recorded.ID != build.ID || recorded.Key != build.Key || recorded.VMName != build.VMName {
			return errors.New("golden build cleanup identity mismatch")
		}
		if err := directoryOnly(s.projectDir(build.Key)); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(s.projectDir(build.Key), "build")); err != nil {
			return fmt.Errorf("remove stopped golden builder disks: %w", err)
		}
		if err := syncDir(s.projectDir(build.Key)); err != nil {
			return err
		}
		if err := os.Remove(s.buildPath(build.Key)); err != nil {
			return fmt.Errorf("remove golden build record: %w", err)
		}
		return syncDir(s.projectDir(build.Key))
	})
}

// Sweep removes unnamed artifacts, but preserves each recorded build directory
// in full, even after a crash. It cannot infer that a VM has stopped.
func (s *Store) Sweep() error {
	return s.locked(func(m *manifest) error {
		builds, err := s.builds()
		if err != nil {
			return err
		}
		owned := map[string]bool{"manifest.json": true, "lock": true}
		for key, e := range m.Entries {
			if e.ID != "" {
				owned[filepath.Join(KeyHash(key), e.ID+".ext4")] = true
			}
		}
		for _, b := range builds {
			owned[filepath.Join(KeyHash(b.Key), "build")] = true
			owned[filepath.Join(KeyHash(b.Key), "build.json")] = true
		}
		return s.sweepDirectory(s.directory, "", owned)
	})
}

func (s *Store) sweepDirectory(dir, prefix string, owned map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("inventory golden directory %s: %w", dir, err)
	}
	for _, e := range entries {
		rel := filepath.Join(prefix, e.Name())
		if owned[rel] {
			continue
		} // Named disks and entire live build directories stay intact.
		path := filepath.Join(dir, e.Name())
		keepParent := false
		for name := range owned {
			if strings.HasPrefix(name, rel+string(filepath.Separator)) {
				keepParent = true
				break
			}
		}
		if keepParent {
			if err := directoryOnly(path); err != nil {
				return err
			}
			if err := s.sweepDirectory(path, rel, owned); err != nil {
				return err
			}
		} else if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove unnamed golden artifact %s: %w", path, err)
		}
	}
	return syncDir(dir)
}
