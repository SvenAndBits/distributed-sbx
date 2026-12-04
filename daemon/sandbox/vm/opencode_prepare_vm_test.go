//go:build sandboxvm

package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

func TestGuestOpenCodeInitializerFailurePreservesOriginalOutput(t *testing.T) {
	const stdout = `unexpected initializer context: {"path":"/fixture/store","message":"quoted output"}`
	const stderr = "Error: create OpenCode guest store: /usr/bin/opencode api get /api/info --standalone: exit status 7\nunknown native failure: permission denied"
	failed := guestOpenCodeCommandFailure("guest OpenCode initializer", 1, stdout, stderr)
	for _, detail := range []string{"guest OpenCode initializer failed with exit 1", stdout, stderr} {
		if !strings.Contains(failed.Error(), detail) {
			t.Fatalf("initializer failure omitted %q: %v", detail, failed)
		}
	}
}

func TestGuestOpenCodeInitializerFailurePreservesVersionReason(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, script, want string }{
		{"unsupported", "echo 'opencode v1.4.0'", "OpenCode 1.4.0"},
		{"unknown", "echo 'native executable: loader initialization failed' >&2; exit 7", "native executable: loader initialization failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			testexec.Write(t, filepath.Join(dir, "opencode"), "#!"+bash+"\n"+tc.script+"\n")
			_, locateErr := opencodeserver.Locate(t.Context(), []string{"PATH=" + dir, "HOME=" + t.TempDir()}, nil)
			if locateErr == nil {
				t.Fatal("Locate accepted an unsupported opencode")
			}
			failed := guestOpenCodeCommandFailure("guest OpenCode initializer", 1, "", "Error: resolve OpenCode guest store: "+locateErr.Error()+"\n")
			for _, detail := range []string{"resolve OpenCode guest store", tc.want, locateErr.Error()} {
				if !strings.Contains(failed.Error(), detail) {
					t.Fatalf("initializer failure omitted %q: %v", detail, failed)
				}
			}
		})
	}
}

func TestGuestOpenCodeVersionFailurePreservesNativeOutput(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), bash, "-c", `printf 'unexpected version response'; printf 'native loader failed: permission denied' >&2; exit 7`)
	stdout, failed := command.Output()
	exited, ok := failed.(*exec.ExitError)
	if !ok || exited.ExitCode() != 7 {
		t.Fatalf("precondition: expected native exit 7: %v", failed)
	}
	guestFailure := guestOpenCodeCommandFailure("guest opencode --version", exited.ExitCode(), string(stdout), string(exited.Stderr))
	for _, detail := range []string{"guest opencode --version", "exit 7", string(stdout), string(exited.Stderr)} {
		if !strings.Contains(guestFailure.Error(), detail) {
			t.Fatalf("version failure omitted %q: %v", detail, guestFailure)
		}
	}
}

// A script that exits non-zero without reading its input, more than the SDK's
// pipe buffers, answers with its own stderr and status, not with the send's
// failure or a cancelled receive. One that reads everything still succeeds.
func TestGuestStdinExecReportsAScriptThatStopsReadingItsInput(t *testing.T) {
	sandboxtest.Require(t)
	archive := os.Getenv(managedImageArchiveEnv)
	if archive == "" {
		t.Fatalf("%s is required; run make sandbox-docker", managedImageArchiveEnv)
	}
	m, ctx := newManager(t)
	image, err := LocateGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	m.UseGuestImage(image)
	if _, err := microsandbox.Image.Load(ctx, archive, managedImage); err != nil {
		t.Fatal(err)
	}
	const topic = "tpc_guest_stdin_exec"
	owns(t, m, topic)
	cpus, memory := 1, 512
	if err := m.Create(ctx, topic, 1, &sandbox.Config{ResolvedImage: managedImage, CPUs: &cpus, Memory: &memory}, noCheckout, nil, nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
		t.Fatal(err)
	}
	sb, err := m.Sandbox(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 256<<10)

	_, stderr, code, err := guestStdinExec(ctx, sb, "/bin/sh", []string{"-c", `echo "refused: $1" >&2; exit 3`, "refuse", "reason"}, nil, body)
	if err != nil {
		t.Fatalf("a script that stopped reading failed the exec: %v", err)
	}
	if code != 3 || strings.TrimSpace(stderr) != "refused: reason" {
		t.Errorf("exit %d, stderr %q, want exit 3 and the script's stderr", code, stderr)
	}

	stdout, _, code, err := guestStdinExec(ctx, sb, "/bin/sh", []string{"-c", `wc -c`}, nil, body)
	if err != nil || code != 0 || strings.TrimSpace(string(stdout)) != "262144" {
		t.Errorf("a script that reads everything: stdout %q, exit %d, %v", stdout, code, err)
	}
}
