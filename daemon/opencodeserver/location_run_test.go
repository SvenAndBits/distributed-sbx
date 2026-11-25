package opencodeserver

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunPreservesNativeFailureAndRedactsKnownPassword(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	const password = "fixture-native-service-password"
	env := []string{"HOME=" + t.TempDir(), "OPENCODE_PASSWORD=" + password}
	_, failed := run(t.Context(), bash, env, nil, "-c", `printf '%s\n' 'unexpected stdout: {"path":"/fixture/store"}'; printf 'unknown native error: permission denied; password=%s\n' "$OPENCODE_PASSWORD" >&2; exit 7`)
	var exited *exec.ExitError
	if !errors.As(failed, &exited) || exited.ExitCode() != 7 {
		t.Fatalf("lost native exit status: %v", failed)
	}
	for _, detail := range []string{bash, "exit status 7", `unexpected stdout: {"path":"/fixture/store"}`, "unknown native error: permission denied", "password=[REDACTED]"} {
		if !strings.Contains(failed.Error(), detail) {
			t.Fatalf("failure omitted %q: %v", detail, failed)
		}
	}
	if strings.Contains(failed.Error(), password) {
		t.Fatal("failure exposed the known native service password")
	}
}

func TestRunPreservesSignalAndContextFailures(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	_, failed := run(t.Context(), bash, []string{"HOME=" + t.TempDir()}, nil, "-c", "kill -TERM $$")
	var exited *exec.ExitError
	if !errors.As(failed, &exited) {
		t.Fatalf("lost signaled native process: %v", failed)
	}
	status, ok := exited.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("lost native signal: %v", failed)
	}
	for _, name := range []string{"deadline", "canceled"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			want := context.DeadlineExceeded
			if name == "canceled" {
				cancel()
				ctx, cancel = context.WithCancel(t.Context())
				cancel()
				want = context.Canceled
			}
			defer cancel()
			_, failed := run(ctx, bash, []string{"HOME=" + t.TempDir()}, nil, "-c", "exit 0")
			if !errors.Is(failed, want) {
				t.Fatalf("lost context failure %v: %v", want, failed)
			}
		})
	}
}

func TestRunBoundsFailureOutputWithoutTruncatingQueryResponses(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	for _, exit := range []string{"0", "9"} {
		t.Run(exit, func(t *testing.T) {
			output, failed := run(t.Context(), bash, []string{"HOME=" + t.TempDir()}, nil, "-c", `printf 'x%.0s' {1..70000}; printf 'native stdout end'; printf 'y%.0s' {1..70000} >&2; printf 'native stderr end' >&2; exit `+exit)
			if exit == "0" {
				if failed != nil || len(output) <= commandOutputLimit || !strings.HasSuffix(string(output), "native stdout end") {
					t.Fatalf("successful native query response changed: %d bytes, %v", len(output), failed)
				}
				return
			}
			if failed == nil {
				t.Fatal("oversized native response succeeded")
			}
			if len(failed.Error()) > 2*commandOutputLimit+1024 {
				t.Fatal("native failure output was not bounded")
			}
			for _, detail := range []string{"exit status 9", "native stdout end", "native stderr end", "output truncated"} {
				if !strings.Contains(failed.Error(), detail) {
					t.Fatalf("bounded failure omitted %q", detail)
				}
			}
		})
	}
}

func TestCommandDiagnosticRedactsBeforeTruncation(t *testing.T) {
	password := strings.Repeat("private-password-", 8)
	output := password + strings.Repeat("x", commandOutputLimit-len(password)/2)
	diagnostic := commandDiagnostic(output, []string{"OPENCODE_PASSWORD=" + password})
	if strings.Contains(diagnostic, "private-password") {
		t.Fatal("truncation exposed part of a known password")
	}
	if !strings.Contains(diagnostic, "[REDACTED]") {
		t.Fatal("known password was not redacted before bounding the diagnostic")
	}
}
