//go:build sandboxvm

package vm

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/internal/testexec"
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
