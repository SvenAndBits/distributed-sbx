// Package sharedir locates the node's share directory, which holds the files
// the node installs but does not compile in.
package sharedir

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Env names the share directory outright, overriding the two places
// resolved from the binary. It is what the Makefile's test targets set so a
// test reads the bundles the build just made rather than a machine's installed
// ones.
const Env = "DISTRIBUTED_SHARE_DIR"

// name is what the directory is called wherever it travels: a package's
// own share tree, named for this project so an operator finding it can tell
// what put it there.
const name = "share/distributed"

// Dir is the node's share directory: the OpenCode bundles under opencode/
// and opencode-login/, built by `make plugins` and carried by every node
// distribution.
//
// They are files rather than an embed because they are built by a different
// toolchain than the daemon is. Embedding them made `go build` depend on a
// JavaScript build having been run first, and the failure when it had not was a
// stale plugin compiled into a fresh binary.
//
// Three places, in order, and the order is the contract:
//
//  1. Env, when it is set. An explicit directory always wins.
//  2. `share/distributed` beside this executable. That is the release tarball,
//     which is untarred onto a PATH by hand and carries its support beside the
//     binary the way the sandbox runtime does — and it is also `make build`,
//     which writes the binary to `bin/` and the bundles to `bin/share`.
//  3. `../share/distributed` from this executable's directory: the .deb, whose
//     binary is `/usr/bin/distributed-node` and whose bundles are under
//     `/usr/share/distributed`, and the guest layer, mounted at
//     `/opt/distributed`.
//
// The executable's path is resolved through symlinks first, because Homebrew
// puts a link in `bin` and the files in a Cellar directory the link points at,
// where the share directory actually is.
//
// The error names every place that was looked at, so an operator can tell
// why the guest's bundled assets are missing.
func Dir() (string, error) {
	if named := os.Getenv(Env); named != "" {
		if _, err := os.Stat(named); err != nil {
			return "", fmt.Errorf("share directory: cannot access %s=%s: %w", Env, named, err)
		}
		return named, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("share directory: locate daemon executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}

	return dirFrom(filepath.Dir(exe))
}

// dirFrom is the resolution itself, given the directory a binary lives in.
//
// Separate from Dir so that both layouts can be exercised against real
// directories rather than against whichever one a test binary happens to sit
// in — which is neither of them.
func dirFrom(dir string) (string, error) {
	tried := []string{
		filepath.Join(dir, name),
		filepath.Join(dir, "..", name),
	}
	for _, candidate := range tried {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}

	return "", fmt.Errorf(
		"share directory: the opencode plugins are not on this machine: looked at %s."+
			" They are built by `make plugins` and carried by the node's package,"+
			" so reinstall it; a test run names a directory in %s",
		strings.Join(tried, ", "), Env,
	)
}
