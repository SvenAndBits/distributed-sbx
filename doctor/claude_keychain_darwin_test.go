//go:build darwin

package doctor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestNativeClaudeKeychainDoctorReadsDaemonProcess(t *testing.T) {
	// Test.Context is cancelled before Cleanup runs. Keep the native child
	// alive until stdin closes and its owned store/socket cleanup completes.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Minute)
	t.Cleanup(cancel)
	binary := filepath.Join(t.TempDir(), "native-node.test")
	build := exec.CommandContext(ctx, "go", "test", "-c", "-o", binary, "./daemon/cmd/distributed-node")
	build.Dir = ".."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build native node fixture: %v: %s", err, output)
	}
	m, installation, service := claudeMachine(t, false)
	// Unix socket paths are short even when the Go test name is long.
	dir, err := os.MkdirTemp("", "claude-diag-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	socket := filepath.Join(dir, "d.sock")
	service.Env[diag.SocketEnv] = socket
	if err := setup.MergeEnv(service.EnvPath, map[string]string{diag.SocketEnv: socket}); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(t.TempDir(), "Library", "Keychains", "isolated.keychain-db")
	child := exec.CommandContext(ctx, binary, "-test.run=^TestNativeClaudeKeychainDiagnosticProcess$")
	child.Env = append(os.Environ(), "HOME="+m.Host.Home, "USER=fixture", "CLAUDE_CONFIG_DIR=/daemon/custom", "CLAUDE_SECURESTORAGE_CONFIG_DIR=", "DISTRIBUTED_DIAGNOSTIC_SERVER_STORE="+store, "DISTRIBUTED_DIAGNOSTIC_SERVER_SOCKET="+socket)
	// Remove any inherited profile override so this process has a genuinely
	// distinct profile from the doctor's invoking shell.
	child.Env = filterClaudeFixtureEnvironment(child.Env)
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	child.Stderr = &stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := input.Close(); err != nil {
			t.Error(err)
		}
		if err := child.Wait(); err != nil {
			t.Errorf("native daemon fixture: %v: %s", err, stderr.String())
		}
	})
	ready := make(chan bool, 1)
	scanner := bufio.NewScanner(output)
	go func() {
		ready <- scanner.Scan() && scanner.Text() == "native-diagnostic-ready"
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("native diagnostic did not start")
		}
	case <-ctx.Done():
		t.Fatal("native diagnostic startup timed out")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/invoking/shell/profile")
	running, findings := macClaudeRuntimeChecks(ctx, m, installation)
	if running == nil || !running.Running || len(findings) != 1 || findings[0].Status != Pass {
		t.Fatalf("native daemon verdict: %+v, %+v", running, findings)
	}
	if strings.Contains(fmtResults(findings), "diagnostic-server-secret") {
		t.Fatal("credential in doctor output")
	}
	report, err := readDiagnostics(ctx, socket)
	if err != nil || report.ClaudeKeychain == nil || report.ClaudeKeychain.Context != "daemon" {
		t.Fatalf("native report: %+v: %v", report, err)
	}
	// A fresh read must observe a real storage failure in the daemon process,
	// not reuse its preceding success or substitute the doctor's shell access.
	// Locked/denied shared-tool calls may show a dialog. Malformed bytes exercise
	// a genuine daemon failure/recovery boundary without provoking unattended UI.
	if _, err := fmt.Fprintln(input, "malform"); err != nil {
		t.Fatal(err)
	}
	locked := make(chan bool, 1)
	go func() { locked <- scanner.Scan() && scanner.Text() == "native-diagnostic-malformed" }()
	select {
	case ok := <-locked:
		if !ok {
			t.Fatal("native malformed-data fixture was not established")
		}
	case <-ctx.Done():
		t.Fatal("malformed-data acknowledgement timed out")
	}
	installation.Path = binary
	m.Host.Run = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == binary && len(args) == 1 && args[0] == "--version" {
			return "native-fixture", nil
		}
		if name != "/usr/bin/env" {
			return "", fmt.Errorf("unexpected fixture program %s", name)
		}
		var env []string
		for _, arg := range args[1:] {
			if arg == binary {
				break
			}
			env = append(env, arg)
		}
		probe := exec.CommandContext(ctx, binary, "-test.run=^TestNativeClaudeKeychainCommandChild$")
		probe.Env = append(append([]string{}, env...), "DISTRIBUTED_DIAGNOSTIC_STORE="+store, "DISTRIBUTED_DIAGNOSTIC_WANT=malformed", "DISTRIBUTED_DIAGNOSTIC_EMIT=1")
		output, err := probe.Output()
		return string(output), err
	}
	_, findings = macClaudeRuntimeChecks(ctx, m, installation)
	if len(findings) != 1 || findings[0].Status != Warn || !strings.Contains(findings[0].Observed, "malformed") {
		t.Fatalf("fresh malformed daemon verdict: %+v", findings)
	}
	encoded, err := json.Marshal(findings)
	if err != nil || bytes.Contains(encoded, []byte("diagnostic-server-secret")) {
		t.Fatal("unsafe doctor finding")
	}
	m.Look = func(name string) (string, error) {
		if name == "distributed-node" {
			return binary, nil
		}
		return "", os.ErrNotExist
	}
	m.Interact = func(context.Context, io.Reader, io.Writer, string, ...string) (string, error) {
		t.Error("post-update check invoked an authorizer without separate consent")
		return "", os.ErrPermission
	}
	// Exercise the updater's real final CheckWithHub path without moving any
	// installed files. Generic update approval cannot authorize Keychain access.
	updated, err := Update(ctx, m, nil, Plan{}, UpdateOptions{Confirm: func(Plan) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	after, found := updated.After.Find(ClaudeKeychainCheck)
	if !found || after.Status != Warn || !strings.Contains(after.Observed, "malformed") {
		t.Fatalf("post-update native verdict: %+v", updated.After.Results)
	}
}

func filterClaudeFixtureEnvironment(env []string) []string {
	var result []string
	for _, value := range env {
		if strings.HasPrefix(value, "CLAUDE_SECURESTORAGE_CONFIG_DIR=") || strings.HasPrefix(value, "CLAUDE_CODE_CUSTOM_OAUTH_URL=") {
			continue
		}
		result = append(result, value)
	}
	return result
}

func fmtResults(results []Result) string {
	var text strings.Builder
	for _, result := range results {
		text.WriteString(result.Observed)
		for _, evidence := range result.Evidence {
			text.WriteString(evidence)
		}
	}
	return text.String()
}
