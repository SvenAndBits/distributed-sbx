package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

const (
	// DataDirEnv names the node's data root: the directory the node keeps its
	// sandbox data under. Unset is DefaultDataRoot under the daemon user's home.
	DataDirEnv = "DISTRIBUTED_DATA_DIR"

	// RuntimeHomeEnv is the microsandbox runtime's state directory variable.
	// The node sets it to DataRoot.Runtime for itself and every child; a value
	// it inherits is replaced, never read.
	RuntimeHomeEnv = "MSB_HOME"
)

// DataRoot is the node's data root, an absolute directory. Everything the node
// keeps for sandboxed topics lives beneath it, one subdirectory per kind of
// data, each named by a method below.
type DataRoot string

// DefaultDataRoot is the data root when DataDirEnv is unset: beside the node's
// credential under ~/.distributed, never the stock runtime's ~/.microsandbox.
func DefaultDataRoot(home string) DataRoot {
	return DataRoot(filepath.Join(home, ".distributed", "data"))
}

// ResolveDataRoot is the data root a node configured with this DataDirEnv value
// uses. An empty value is the default under home, which Use creates. A set
// value must be an absolute path, because the daemon's working directory is
// not the operator's shell's, and an existing directory: the node creates only
// its subdirectories, never a configured root.
func ResolveDataRoot(configured, home string) (DataRoot, error) {
	if configured != "" {
		if !filepath.IsAbs(configured) {
			return "", fmt.Errorf("%s must be an absolute path, got %q", DataDirEnv, configured)
		}
		root := filepath.Clean(configured)
		info, err := os.Stat(root)
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			return "", fmt.Errorf("the data directory %s (%s) does not exist: create it; the node creates only its subdirectories: %w", root, DataDirEnv, fs.ErrNotExist)
		case err != nil:
			return "", fmt.Errorf("the data directory %s (%s) could not be looked at: %w", root, DataDirEnv, err)
		case !info.IsDir():
			return "", fmt.Errorf("the data directory %s (%s) is not a directory", root, DataDirEnv)
		}
		return DataRoot(root), nil
	}
	if home == "" {
		return "", errors.New("no data root: the home directory is unknown and " + DataDirEnv + " is unset")
	}
	return DefaultDataRoot(home), nil
}

// DataRootFromEnv is ResolveDataRoot for this process: DataDirEnv from its
// environment, and its user's home for the default.
func DataRootFromEnv() (DataRoot, error) {
	if configured := os.Getenv(DataDirEnv); configured != "" {
		return ResolveDataRoot(configured, "")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("no data root: %s is unset and the home directory is unknown: %w", DataDirEnv, err)
	}
	return DefaultDataRoot(home), nil
}

// Runtime is the microsandbox runtime's home: sandboxes, snapshots, images, the
// runtime's database and the managed volume store.
func (r DataRoot) Runtime() string { return filepath.Join(string(r), "runtime") }

// ProjectImageStaging holds operation-owned OCI archives until runtime import.
func (r DataRoot) ProjectImageStaging() string {
	return filepath.Join(string(r), "project-image-staging")
}

// Instrumentation holds the node's sandbox instrumentation samples, one
// directory per sandbox (daemon/sandbox/instrument). The node creates it.
func (r DataRoot) Instrumentation() string { return filepath.Join(string(r), "instrumentation") }

// Logs holds the sandbox runtime's logs, one directory per sandbox, named after
// it, which the runtime writes and the node deletes by age (daemon/sandbox/vm,
// daemon/sandbox/retention). Beside the runtime home rather than in each
// sandbox's directory there, so a log outlives the sandbox that wrote it. The
// node creates it.
func (r DataRoot) Logs() string { return filepath.Join(string(r), "logs") }

// Golden holds per-project Docker golden disks and recoverable builder disks.
func (r DataRoot) Golden() string { return filepath.Join(string(r), "golden") }

// The runtime keeps per-sandbox Unix sockets under its home (the pinned fork's
// crates/runtime/lib/client/ipc.rs, sandbox_socket_paths). The longest one a
// boot requires is the canonical control endpoint
// run/sandboxes/<24 hex digits>/control.sock; the legacy agent link a boot
// also requires, run/agent/<32 hex digits>.sock, is shorter. The legacy
// control link, run/agent/<32 hex digits>.control.sock, is longer but
// optional: the runtime logs a warning and boots without it.
const runtimeSocketSuffixBytes = len("/run/sandboxes/") + canonicalSocketHashHexDigits + len("/control.sock")

// canonicalSocketHashHexDigits is the fork's CANONICAL_SOCKET_HASH_BYTES (12),
// hex-encoded.
const canonicalSocketHashHexDigits = 2 * 12

// The size of sockaddr_un's sun_path. The runtime requires a socket path to be
// shorter than it, leaving room for the terminating NUL.
const (
	linuxSunPathBytes  = 108
	darwinSunPathBytes = 104
)

// sunPathBytes is sun_path's size on goos; Linux's elsewhere, as the runtime
// runs only on Linux and macOS.
func sunPathBytes(goos string) int {
	if goos == "darwin" {
		return darwinSunPathBytes
	}
	return linuxSunPathBytes
}

// CheckSocketPaths refuses a data root whose runtime home would make the
// runtime's longest Unix socket path too long for goos.
func (r DataRoot) CheckSocketPaths(goos string) error {
	longest := len(r.Runtime()) + runtimeSocketSuffixBytes
	limit := sunPathBytes(goos)
	if longest < limit {
		return nil
	}
	allowed := limit - 1 - runtimeSocketSuffixBytes - len(r.Runtime()) + len(r)
	return fmt.Errorf("the data directory %s is too long: the sandbox runtime's longest Unix socket path under it is %d bytes,"+
		" and %s allows paths shorter than %d bytes; set %s to a path of at most %d bytes",
		r, longest, goos, limit, DataDirEnv, allowed)
}

// Use creates the runtime home — and the root itself only when it is the
// default, as ResolveDataRoot refuses a configured root that is not there —
// and points this process at it (Export). It runs before the first SDK call.
func (r DataRoot) Use() error {
	if err := r.CheckSocketPaths(runtime.GOOS); err != nil {
		return err
	}
	home := r.Runtime()
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("create the sandbox runtime home %s: %w", home, err)
	}
	return r.Export()
}

// Export points this process's RuntimeHomeEnv at the runtime home, replacing
// any inherited value, and creates nothing: the SDK and the runtime read the
// variable when they load, and every child this process starts inherits it.
// A root too long for the runtime's sockets is refused.
func (r DataRoot) Export() error {
	if err := r.CheckSocketPaths(runtime.GOOS); err != nil {
		return err
	}
	home := r.Runtime()
	if err := os.Setenv(RuntimeHomeEnv, home); err != nil {
		return fmt.Errorf("set %s to %s: %w", RuntimeHomeEnv, home, err)
	}
	return nil
}
