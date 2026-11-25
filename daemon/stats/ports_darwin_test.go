package stats

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDarwinPortQueries(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Fatalf("native query tests require lsof: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	t.Run("ports cancellation", func(t *testing.T) {
		if ports, err := Ports(ctx, []int{os.Getpid()}); !errors.Is(err, context.Canceled) || ports != nil {
			t.Fatalf("canceled ports query = %v, %v", ports, err)
		}
	})
	t.Run("cwd cancellation", func(t *testing.T) {
		if cwds, err := lsofCwdsOf(ctx, []int{os.Getpid()}); !errors.Is(err, context.Canceled) || cwds != nil {
			t.Fatalf("canceled cwd query = %v, %v", cwds, err)
		}
	})
	t.Run("completed queries with an exited pid", func(t *testing.T) {
		child := exec.CommandContext(t.Context(), "bash", "-c", "exit 0")
		if err := child.Run(); err != nil {
			t.Fatalf("start and reap a process: %v", err)
		}
		gone := child.Process.Pid
		if ports, err := Ports(t.Context(), []int{gone}); err != nil || len(ports) != 0 {
			t.Fatalf("exited pid's ports = %v, %v", ports, err)
		}
		if cwds, err := lsofCwdsOf(t.Context(), []int{gone}); err != nil || len(cwds) != 0 {
			t.Fatalf("exited pid's cwd = %v, %v", cwds, err)
		}
		here, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		here, err = filepath.EvalSymlinks(here)
		if err != nil {
			t.Fatal(err)
		}
		cwds, err := lsofCwdsOf(t.Context(), []int{os.Getpid(), gone})
		if err != nil || len(cwds) != 1 || cwds[os.Getpid()] != here {
			t.Fatalf("live and exited pids' cwds = %v, %v; want %d: %s", cwds, err, os.Getpid(), here)
		}
	})
	t.Run("empty queries do not execute lsof", func(t *testing.T) {
		// No executable and a canceled context: an empty query must return
		// without starting a command, not inspect and then filter the machine.
		t.Setenv("PATH", t.TempDir())
		if ports, err := Ports(ctx, nil); err != nil || len(ports) != 0 {
			t.Fatalf("empty ports query = %v, %v", ports, err)
		}
		if cwds, err := lsofCwdsOf(ctx, nil); err != nil || len(cwds) != 0 {
			t.Fatalf("empty cwd query = %v, %v", cwds, err)
		}
	})
}
