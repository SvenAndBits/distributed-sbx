//go:build sandboxvm

package smoke

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// stepRuntimeLogs is where the runtime writes the topic's logs: in the
// sandbox's directory under the data root's log directory, not in the runtime
// home, reached from the sandbox through the runtime's logs link — which the
// deny reader the earlier steps proved streams through — and read by the
// diagnostics reader the suites print on a failure.
func stepRuntimeLogs(t *testing.T, s *smoke) {
	dir := requireLogLink(t)
	runtimeLog := filepath.Join(dir, "runtime.log")
	content, err := os.ReadFile(runtimeLog)
	if err != nil {
		t.Fatalf("the runtime log is not in the log directory: %v", err)
	}
	// The denials the previous step provoked are runtime log lines.
	if len(content) == 0 {
		t.Fatalf("%s is empty after a denied egress", runtimeLog)
	}
	requireDiagnosticsRead(t, string(content))

	entries, err := s.sandbox(t).Logs(s.ctx, microsandbox.LogOptions{Sources: []microsandbox.LogSource{microsandbox.LogSourceSystem}})
	if err != nil {
		t.Fatalf("reading the system logs through the SDK: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("the SDK's log reader found no system entries through the logs link")
	}
}

// requireLogLink asserts the sandbox's logs entry under the runtime home is a
// link to the sandbox's directory under the data root's log directory, and
// answers that directory.
func requireLogLink(t *testing.T) string {
	t.Helper()
	name, err := vm.SandboxName(smokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	dir := vm.LogDir(sandboxtest.LogRoot(t), name)
	sandboxes := runtimeSandboxes(t)
	link := filepath.Join(sandboxes, name, "logs")
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("the sandbox has no logs entry: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is a %v, want a link to %s", link, info.Mode().Type(), dir)
	}
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("the log directory %s: %v", dir, err)
	}
	if target != want {
		t.Fatalf("%s links to %s, want %s", link, target, want)
	}
	return dir
}

// requireLogsOutlive asserts the topic's runtime log is still in the log
// directory, with what it held before, after its sandbox was removed, and
// that the diagnostics reader still reads it.
func requireLogsOutlive(t *testing.T, before string) {
	t.Helper()
	name, err := vm.SandboxName(smokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	sandboxes := runtimeSandboxes(t)
	if _, err := os.Lstat(filepath.Join(sandboxes, name)); !os.IsNotExist(err) {
		t.Fatalf("precondition: the sandbox directory of %s is still there: %v", name, err)
	}
	content, err := os.ReadFile(filepath.Join(vm.LogDir(sandboxtest.LogRoot(t), name), "runtime.log"))
	if err != nil {
		t.Fatalf("the runtime log did not outlive the sandbox: %v", err)
	}
	if !strings.HasPrefix(string(content), before) {
		t.Fatal("the runtime log lost what it held before the sandbox was removed")
	}
	requireDiagnosticsRead(t, string(content))
}

// requireDiagnosticsRead asserts SandboxDiagnostics reads the runtime log
// whose content is runtimeLog.
func requireDiagnosticsRead(t *testing.T, runtimeLog string) {
	t.Helper()
	name, err := vm.SandboxName(smokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(runtimeLog), "\n")
	last := lines[len(lines)-1]
	report := vm.SandboxDiagnostics(sandboxtest.LogRoot(t), name)
	if !strings.Contains(report, last) {
		t.Fatalf("the diagnostics do not carry the runtime log's last line %q:\n%s", last, report)
	}
}

// runtimeSandboxes is the runtime home's directory of sandboxes, under the
// suite's data root.
func runtimeSandboxes(t *testing.T) string {
	t.Helper()
	root, err := setup.DataRootFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root.Runtime(), "sandboxes")
}

// runtimeLogNow is the topic's runtime log as it stands.
func runtimeLogNow(t *testing.T) string {
	t.Helper()
	name, err := vm.SandboxName(smokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(vm.LogDir(sandboxtest.LogRoot(t), name), "runtime.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
