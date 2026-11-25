package vm

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// HostMount is where the host paths the config allowlists are mounted in the
// guest. Each entry becomes its own read-only mount underneath it.
const HostMount = "/mnt/host"

// ErrEscapesCheckout is what an exposed path that resolves outside the host
// checkout fails with. The config check that ran when the file was read is a
// syntactic one — `../secrets` is refused there — and this is the same rule
// enforced against the filesystem, where a symlink can point anywhere.
var ErrEscapesCheckout = errors.New("resolves outside the host checkout")

// exposedPath is one host.expose entry, resolved: the real path on the host and
// the guest path it is mounted at.
type exposedPath struct {
	// Guest is the absolute path in the VM, under HostMount.
	Guest string
	// Host is the resolved absolute path on this machine: symlinks followed, so
	// what is mounted is the file or directory itself rather than a link the
	// guest would have nothing to follow to.
	Host string
}

// exposedPaths resolves a config's host.expose list against a real checkout and
// returns one mount per entry, in the order the list names them.
//
// Symlinks are resolved and anything landing outside the checkout is refused —
// a link, a link inside an exposed directory, or a checkout path that is itself
// reached through one. A missing path is refused too: an allowlist naming a file
// that is not there is a config the operator wants to hear about, not one to
// quietly expose less than it says.
func exposedPaths(checkout string, expose []string) ([]exposedPath, error) {
	if len(expose) == 0 {
		return nil, nil
	}

	// The checkout itself may be reached through a symlink — /tmp on macOS is —
	// so containment is decided between resolved paths on both sides.
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return nil, fmt.Errorf("host checkout %s: %w", checkout, err)
	}

	var paths []exposedPath
	for i, entry := range expose {
		rel := path.Clean(entry)
		resolved, err := resolve(root, filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, fmt.Errorf("host.expose[%d]: %s: %w", i, entry, err)
		}

		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("host.expose[%d]: %s: %w", i, entry, err)
		}
		if info.IsDir() {
			if err := checkTree(root, resolved, map[string]struct{}{}); err != nil {
				return nil, fmt.Errorf("host.expose[%d]: %s: %w", i, entry, err)
			}
		} else if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("host.expose[%d]: %s is not a regular file or a directory", i, entry)
		}

		paths = append(paths, exposedPath{Guest: path.Join(HostMount, rel), Host: resolved})
	}
	if err := refuseNesting(expose, paths); err != nil {
		return nil, err
	}
	return paths, nil
}

// refuseNesting refuses an allowlist naming a path inside another path it also
// names, and one naming the same path twice.
//
// Each entry is a mount of its own, so `[scripts, scripts/setup.sh]` would ask
// the runtime to mount a file inside a directory it has already mounted
// read-only — a mount point the guest cannot create, and in an order a map does
// not fix. It is a config the operator can write and one the copy this replaced
// handled, so it is refused here, by name, rather than left to fail as a boot
// error naming neither entry.
func refuseNesting(expose []string, paths []exposedPath) error {
	for i, outer := range paths {
		for j, inner := range paths {
			if i == j {
				continue
			}
			if inner.Guest == outer.Guest {
				// Reported once, against the later of the two.
				if j > i {
					return fmt.Errorf("host.expose[%d]: %s is already exposed by host.expose[%d]: %s",
						j, expose[j], i, expose[i])
				}
				continue
			}
			if strings.HasPrefix(inner.Guest, outer.Guest+"/") {
				return fmt.Errorf("host.expose[%d]: %s is inside host.expose[%d]: %s, which is exposed too",
					j, expose[j], i, expose[i])
			}
		}
	}
	return nil
}

// checkTree walks an exposed directory and holds every symlink in it to the same
// containment rule as a directly exposed path.
//
// This is a config check, not the containment, and the difference matters now
// that the directory is mounted rather than copied. It runs once, when the VM is
// created, and the mount is live — a link added to the directory afterwards is
// never seen by it. What stops that mattering is that a symlink crosses the
// boundary as a symlink: the guest resolves it in its own namespace, against its
// own filesystem, and the host-side share never follows one out of itself. So a
// link pointing at /etc/shadow reaches the guest's /etc/shadow, not this
// machine's. The walk is here because an allowlist naming a path that leaves the
// checkout is a config the operator wants told about, loudly, rather than one
// that quietly exposes nothing.
//
// Only symlinks are examined: WalkDir does not follow them, so every other entry
// it reports is physically under a directory already known to be inside the
// checkout and cannot leave it.
//
// `seen` holds the resolved directories already being walked, which is what
// stops a symlink pointing back at one of its own parents from being followed
// for ever.
func checkTree(root, dir string, seen map[string]struct{}) error {
	if _, loop := seen[dir]; loop {
		return fmt.Errorf("%s is a symlink loop", dir)
	}
	seen[dir] = struct{}{}

	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		resolved, err := resolve(root, p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if info.IsDir() {
			return checkTree(root, resolved, seen)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walking %s: %w", dir, err)
	}
	return nil
}

// resolve follows the symlinks on a path and reports the real file, refusing one
// that leaves the checkout.
func resolve(root, p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("resolving: %w", err)
	}
	if !within(root, resolved) {
		return "", fmt.Errorf("%s %w", resolved, ErrEscapesCheckout)
	}
	return resolved, nil
}

// within reports whether a resolved path is the root or sits under it. Both
// sides are already resolved, so this is the whole of the check.
func within(root, p string) bool {
	if p == root {
		return true
	}
	return strings.HasPrefix(p, root+string(filepath.Separator))
}
