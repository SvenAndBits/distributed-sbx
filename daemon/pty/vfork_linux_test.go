package pty

import (
	"context"
	"fmt"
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

func TestFreezeDoesNotStopUnseenVforkChildWithItsParent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	binary := filepath.Join(dir, "vfork-barrier")
	build := exec.CommandContext(ctx, "cc", "-o", binary, "testdata/vfork_barrier.c")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile native vfork fixture: %v\n%s", err, output)
	}
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	gatePath := filepath.Join(dir, "gate")
	if err := unix.Mkfifo(gatePath, 0o600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(gatePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Close() })
	p, a, err := StartAttached(Spec{Argv: []string{binary, gatePath, cat}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	defer a.Detach()
	var output strings.Builder
	marker := func(name string) int {
		t.Helper()
		pattern := regexp.MustCompile(regexp.QuoteMeta(name) + ` (\d+)`)
		for {
			if match := pattern.FindStringSubmatch(output.String()); match != nil {
				pid, err := strconv.Atoi(match[1])
				if err != nil {
					t.Fatal(err)
				}
				identity := readProcessState(pid)
				if identity.Err != nil || identity.Dead {
					t.Fatalf("fixture child not alive: %+v", identity)
				}
				t.Cleanup(func() {
					if current := readProcessState(pid); current.Birth == identity.Birth {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				})
				return pid
			}
			select {
			case event, ok := <-a.Output():
				if !ok {
					t.Fatalf("fixture exited before %s: %s", name, output.String())
				}
				output.Write(event.Data)
			case <-ctx.Done():
				t.Fatalf("fixture did not report %s: %s", name, output.String())
			}
		}
	}
	siblingPID := marker("sibling")
	root := p.cmd.Process.Pid
	reads, childPID := 0, 0
	census := func(ctx context.Context, pid int) ([]Proc, error) {
		found, err := descendants(ctx, pid)
		if err == nil && reads == 0 {
			// Create the child AFTER the real initial census. It is still in the
			// root group and holds its parent in vfork until the second gate byte.
			if len(found) != 2 {
				return nil, fmt.Errorf("expected root and sibling, got %d processes", len(found))
			}
			if _, err := gate.Write([]byte("x")); err != nil {
				return nil, err
			}
			childPID = marker("vfork")
			if id := readProcessState(childPID); id.PGID != root || id.PPID != root {
				return nil, fmt.Errorf("vfork child left the root group before its gate: %+v", id)
			}
		}
		reads++
		return found, err
	}
	released := false
	ack := func(ctx context.Context, one Proc) error {
		if !released {
			released = true
			if _, err := gate.Write([]byte("x")); err != nil {
				return err
			}
		}
		deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return waitStopped(deadline, one)
	}
	held, err := p.freezeWith(root, census, ack)
	if err != nil {
		t.Fatal(err)
	}
	captured := map[int]bool{}
	for _, one := range held {
		captured[one.PID] = true
	}
	if len(held) != 3 || held[0].PID != root || !captured[siblingPID] || !captured[childPID] {
		t.Fatalf("incorrect capture: held=%+v", held)
	}
	if err := resumeEnding(held); err != nil {
		t.Fatal(err)
	}
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	for name, pid := range map[string]int{"sibling": siblingPID, "vfork child": childPID} {
		if id := readProcessState(pid); !id.Dead {
			t.Fatalf("%s survived: %+v", name, id)
		}
	}
}
