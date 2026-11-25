package pty

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCleanupFollowsDescendantAcrossGroupChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "group-escape")
	if output, err := exec.CommandContext(ctx, "cc", "-o", binary, "testdata/group_escape.c").CombinedOutput(); err != nil {
		t.Fatalf("compile group escape fixture: %v\n%s", err, output)
	}
	gatePath := filepath.Join(t.TempDir(), "gate")
	if err := unix.Mkfifo(gatePath, 0o600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(gatePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Close() })
	p, a, err := StartAttached(Spec{
		Argv: []string{"bash", "--noprofile", "--norc", "-c", `"$1" < "$2" & wait`, "bash", binary, gatePath},
		Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	defer a.Detach()
	var output strings.Builder
	wait := func(marker string) {
		t.Helper()
		for !strings.Contains(output.String(), marker) {
			select {
			case event, ok := <-a.Output():
				if !ok {
					t.Fatalf("fixture exited before %s: %s", marker, output.String())
				}
				output.Write(event.Data)
			case <-ctx.Done():
				t.Fatalf("fixture did not report %s: %s", marker, output.String())
			}
		}
	}
	wait("before ")
	root := p.cmd.Process.Pid
	tree, err := descendants(ctx, root)
	if err != nil || len(tree) != 2 {
		t.Fatalf("expected real bash and gated helper: %v / %v", tree, err)
	}
	child := tree[1]
	if child.PPID != root || child.Identity.PGID != root || child.Identity.Birth == "" {
		t.Fatalf("helper must initially belong to root group: %+v", child)
	}
	t.Cleanup(func() {
		if id := readProcessState(child.PID); id.Birth == child.Identity.Birth {
			_ = syscall.Kill(child.PID, syscall.SIGKILL)
		}
	})
	escaped := false
	held, err := p.freezeWith(root, descendants, func(ctx context.Context, one Proc) error {
		if err := waitStopped(ctx, one); err != nil {
			return err
		}
		if !escaped && one.PID == root {
			// Both identities have been captured. Only the root is stopped;
			// release setsid before cleanup signals the captured child.
			if _, err := gate.Write([]byte("x")); err != nil {
				return err
			}
			wait(fmt.Sprintf("escaped %d", child.PID))
			id := readProcessState(child.PID)
			if id.Err != nil || id.Birth != child.Identity.Birth || id.PGID != child.PID {
				return fmt.Errorf("missing same-lifetime group transition: %+v", id)
			}
			escaped = true
		}
		return nil
	})
	if !escaped {
		t.Fatal("cleanup did not observe the real group transition")
	}
	if err != nil || len(held) != 2 {
		t.Fatalf("freeze lost private descendant after setsid: %v / %v", held, err)
	}
	// Use the original census group deliberately: a group sweep alone
	// cannot reach this child even though capture placed it in that group.
	if err := killCapturedWith(tree, func(one Proc) error {
		return signalRootGroup(one, syscall.SIGKILL)
	}, func(one Proc) error { return signalIdentity(one, syscall.SIGKILL) }); err != nil {
		t.Fatal(err)
	}
	if err := gone([]Proc{child}); err != nil {
		t.Fatal(err)
	}
	if err := p.closeWithin(killPatience); err != nil {
		t.Fatal(err)
	}
}
