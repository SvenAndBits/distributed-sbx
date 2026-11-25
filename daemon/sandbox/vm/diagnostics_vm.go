//go:build sandboxvm

package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// diagnosticsTail bounds each log this reads. A guest console is unbounded and
// a test failure is read in a terminal; the end is where the cause is.
const diagnosticsTail = 4 << 10

// SandboxDiagnostics is what the runtime and the guest left behind for one
// sandbox: the tail of the runtime log and the tail of the guest console, read
// out of the sandbox's directory under logRoot, the log root its manager was
// given (setup.DataRoot.Logs). The logs outlive the sandbox, so they are there
// to read after a failed boot removed it.
//
// For the tagged suites, where a stop the runtime would not confirm says only
// that a run did not shut down cleanly — the reason is in the guest's console
// and in the runtime's log, and those live under a data root the suite made
// for itself and which is gone before anybody can look.
func SandboxDiagnostics(logRoot, name string) string {
	dir := LogDir(logRoot, name)
	var report strings.Builder
	fmt.Fprintf(&report, "sandbox %s, from %s:", name, dir)
	for _, log := range []struct{ what, file string }{
		{"runtime log", "runtime.log"},
		{"guest console", "kernel.log"},
	} {
		fmt.Fprintf(&report, "\n--- %s ---\n%s", log.what, logTail(filepath.Join(dir, log.file)))
	}
	return report.String()
}

// logTail is the last diagnosticsTail bytes of one file, or why there are none.
func logTail(path string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("unreadable: %v\n", err)
	}
	if len(content) > diagnosticsTail {
		content = content[len(content)-diagnosticsTail:]
	}
	if len(content) == 0 {
		return "empty\n"
	}
	return string(content) + "\n"
}
