//go:build sandboxvm

package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What a failing suite prints: the end of both logs, and, for a log that is not
// there, the reason instead of an empty section that reads like a quiet guest.
func TestSandboxDiagnosticsReportsBothLogTails(t *testing.T) {
	root := t.TempDir()
	const name = "distributed-diagnostics"
	logs := filepath.Join(root, name)
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	console := strings.Repeat("x", diagnosticsTail) + "the last line of the guest console"
	if err := os.WriteFile(filepath.Join(logs, "kernel.log"), []byte(console), 0o644); err != nil {
		t.Fatal(err)
	}
	report := SandboxDiagnostics(root, name)
	if !strings.Contains(report, name) || !strings.Contains(report, logs) {
		t.Fatalf("report names neither the sandbox nor where it looked:\n%s", report)
	}
	if !strings.Contains(report, "the last line of the guest console") {
		t.Fatalf("report dropped the tail of the guest console:\n%s", report)
	}
	if strings.Contains(report, strings.Repeat("x", diagnosticsTail)) {
		t.Fatalf("report carried the whole guest console, not its tail (%d bytes)", len(report))
	}
	if !strings.Contains(report, "runtime log") || !strings.Contains(report, "unreadable") {
		t.Fatalf("report does not say why there is no runtime log:\n%s", report)
	}
}
