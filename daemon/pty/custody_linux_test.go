package pty

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestEndRetainsUnreapedDescendantAcrossRetries(t *testing.T) {
	const isolated = "DISTRIBUTED_TEST_CLEANUP_CUSTODY"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if os.Getenv(isolated) == "" {
		// Subreaper state is process-wide. Isolate it from the other PTY tests.
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEndRetainsUnreapedDescendantAcrossRetries$", "-test.v")
		cmd.Env = append(os.Environ(), isolated+"=1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated custody regression: %v\n%s", err, output)
		}
		t.Logf("%s", output)
		return
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "cleanup-custody")
	build := exec.CommandContext(ctx, "cc", "-o", binary, "testdata/cleanup_custody.c")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile custody fixture: %v\n%s", err, output)
	}
	p, a, err := StartAttached(Spec{Argv: []string{binary}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	defer a.Detach()
	var output strings.Builder
	pattern := regexp.MustCompile(`escaped (\d+)\r?\n`)
	child := 0
	for child == 0 {
		select {
		case event, ok := <-a.Output():
			if !ok {
				t.Fatal("fixture exited before detached child readiness")
			}
			output.Write(event.Data)
			if match := pattern.FindStringSubmatch(output.String()); match != nil {
				child, err = strconv.Atoi(match[1])
				if err != nil {
					t.Fatal(err)
				}
			}
		case <-ctx.Done():
			t.Fatal("fixture did not create detached child")
		}
	}
	id := readProcessState(child)
	if id.Err != nil || id.Dead || id.Birth == "" || id.PPID != p.cmd.Process.Pid || id.PGID != child {
		t.Fatalf("fixture lacks live escaped descendant: %+v", id)
	}
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			if current := readProcessState(child); current.Birth == id.Birth {
				_ = syscall.Kill(child, syscall.SIGKILL)
			}
			_, _ = unix.Wait4(child, nil, 0, nil)
		}
	})
	confirm := func(procs []Proc) error { return goneWithin(procs, 0) }
	assertSurvivor := func(err error) {
		t.Helper()
		var survivors *SurvivorsError
		if !errors.As(err, &survivors) || len(survivors.Survivors) != 1 || survivors.Survivors[0].PID != child || survivors.Survivors[0].Identity.Birth != id.Birth {
			t.Fatalf("cleanup lost unresolved descendant %d: %v", child, err)
		}
	}
	assertSurvivor(p.endWith(confirm))
	select {
	case <-p.Exited():
	default:
		t.Fatal("root was not reaped after first termination")
	}
	// Observe actual kernel exit without consuming the adopted child's wait
	// status. Only this test can reap it, so disappearance cannot race the retry.
	var info unix.Siginfo
	if err := unix.Waitid(unix.P_PID, child, &info, unix.WEXITED|unix.WNOWAIT, nil); err != nil {
		t.Fatal(err)
	}
	if current := readProcessState(child); !current.Dead || current.Birth != id.Birth || current.PPID != os.Getpid() {
		t.Fatalf("descendant was not retained by controlled reaper: %+v", current)
	}
	assertSurvivor(p.endWith(confirm))
	assertSurvivor(p.endWith(confirm))
	if _, err := unix.Wait4(child, nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	reaped = true
	if err := p.End(); err != nil {
		t.Fatalf("cleanup after descendant reap: %v", err)
	}
}
