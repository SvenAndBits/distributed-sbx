package pty

import (
	"context"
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

func TestZombieLeaderRetainsLiveWorkersAndTheirChildren(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	binary := filepath.Join(dir, "zombie-leader")
	build := exec.CommandContext(ctx, "cc", "-pthread", "-o", binary, "testdata/zombie_leader.c")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile native zombie-leader fixture: %v\n%s", err, output)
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
	root := p.cmd.Process.Pid
	// The worker is gated until its leader has really exited. Reading the native
	// state synchronizes pthread_exit.
	tick := time.NewTicker(killPoll)
	defer tick.Stop()
	for {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(root), "stat"))
		if err != nil {
			t.Fatal(err)
		}
		at := strings.LastIndex(string(data), ") ")
		if at >= 0 && strings.HasPrefix(string(data)[at+2:], "Z ") {
			break
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("fixture leader did not exit")
		}
	}
	before, err := p.Tree()
	if err != nil || len(before) != 1 || before[0].Identity.Birth == "" || before[0].Identity.Dead {
		t.Fatalf("zombie leader hid its live worker: %+v %v", before, err)
	}
	if stopped, err := stoppedState(before[0]); err != nil || stopped {
		t.Fatalf("running worker accepted as stopped: %t %v", stopped, err)
	}
	if _, err := gate.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	pattern := regexp.MustCompile(`child (\d+)`)
	child := 0
	for child == 0 {
		select {
		case event, ok := <-a.Output():
			if !ok {
				t.Fatal("worker exited before creating its child")
			}
			output.Write(event.Data)
			if match := pattern.FindStringSubmatch(output.String()); match != nil {
				child, err = strconv.Atoi(match[1])
				if err != nil {
					t.Fatal(err)
				}
			}
		case <-ctx.Done():
			t.Fatal("worker did not create its child")
		}
	}
	identity := readProcessState(child)
	t.Cleanup(func() {
		if current := readProcessState(child); current.Birth == identity.Birth {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	})
	found, err := p.Tree()
	if err != nil || len(found) != 2 || found[1].PID != child {
		t.Fatalf("zombie leader hid worker's child: %+v %v", found, err)
	}
	if err := p.End(); err != nil {
		t.Fatal(err)
	}
	if id := readProcessState(child); !id.Dead {
		t.Fatalf("worker's private child survived: %+v", id)
	}
}
