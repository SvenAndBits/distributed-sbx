package stats

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A real child process, started in a directory of the test's own, holds a
// real listener: its row carries that directory as the process sees it.
func TestAListenersRowCarriesItsHoldersWorkingDirectory(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Cleanup closes stdin and waits; t.Context is canceled before cleanup.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestTCPListenerChild$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "STATS_TCP_CHILD_ADDRESS=127.0.0.1:0", "STATS_TCP_CHILD_NETWORK=tcp4")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stdin.Close(); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatalf("child listener not ready: %v", err)
	}

	ports, err := Ports(t.Context(), []int{cmd.Process.Pid})
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != 1 {
		t.Fatalf("the child's ports = %+v, want its one listener", ports)
	}
	if ports[0].Cwd != dir {
		t.Errorf("the listener's cwd = %q, want %q", ports[0].Cwd, dir)
	}
	if ports[0].Container != "" {
		t.Errorf("a host listener names container %q", ports[0].Container)
	}

	// Removed under the process, the directory reads as "<dir> (deleted)",
	// which names nothing; the row then has no cwd.
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	cwds, err := procCwds([]int{cmd.Process.Pid})
	if err != nil {
		t.Fatal(err)
	}
	if cwd, found := cwds[cmd.Process.Pid]; found {
		t.Errorf("a deleted working directory reads %q", cwd)
	}
}

// A process that has gone has no working directory to read, and that is an
// empty cwd rather than a failed sample.
func TestAGoneProcessHasNoWorkingDirectory(t *testing.T) {
	cwds, err := procCwds([]int{os.Getpid(), 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	here, err = filepath.EvalSymlinks(here)
	if err != nil {
		t.Fatal(err)
	}
	if cwds[os.Getpid()] != here {
		t.Errorf("this process's cwd = %q, want %q", cwds[os.Getpid()], here)
	}
	if cwd, found := cwds[1<<30]; found {
		t.Errorf("a pid that does not exist has cwd %q", cwd)
	}
}

// TestTCPListenerChild is the subprocess the test above starts: it holds one
// listener and keeps it until its stdin closes. Run on its own it does nothing.
func TestTCPListenerChild(t *testing.T) {
	address := os.Getenv("STATS_TCP_CHILD_ADDRESS")
	if address == "" {
		return
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), os.Getenv("STATS_TCP_CHILD_NETWORK"), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if _, err := fmt.Fprintln(os.Stdout, listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
