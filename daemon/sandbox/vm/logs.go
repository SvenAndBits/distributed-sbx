package vm

import (
	"path/filepath"
	"strings"
)

// The files the runtime writes and holds in a sandbox's log directory while
// the sandbox runs (the pinned fork's crates/runtime/lib/runner/logging.rs,
// runner/exec_log.rs and client/boot_error.rs). Everything else the runtime leaves there is an
// archive: <file>.<UTC time>[-<n>], and its compressed forms .gz and
// .gz.partial.
var liveLogFiles = map[string]bool{
	"runtime.log":     true,
	"exec.log":        true,
	"kernel.log":      true,
	"boot-error.json": true,
	"log-dir.lock":    true,
}

// rotatedLogs are the logs the runtime rotates into a numbered chain, .1 the
// newest, before it archives the oldest.
var rotatedLogs = []string{"runtime.log", "exec.log"}

// rotatedLogCount is the length of that chain: the fork's MAX_ROTATED_FILES
// plus one. The SDK's log readers read exactly this chain.
const rotatedLogCount = 4

// LogDir is the directory a sandbox's runtime logs go to under the node's log
// root (setup.DataRoot.Logs).
func LogDir(root, sandbox string) string { return filepath.Join(root, sandbox) }

// IsLiveLog reports whether a file in a sandbox's log directory, by name, is
// one the runtime writes or holds while the sandbox exists: the live logs,
// their numbered rotations, the boot error and the directory's lock. The log
// retention sweeper keeps these for every sandbox the runtime still holds and
// deletes the archives by age.
func IsLiveLog(name string) bool {
	if liveLogFiles[name] {
		return true
	}
	for _, log := range rotatedLogs {
		index, ok := strings.CutPrefix(name, log+".")
		if ok && len(index) == 1 && index[0] >= '1' && index[0] <= '0'+rotatedLogCount {
			return true
		}
	}
	return false
}
