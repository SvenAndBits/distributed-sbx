package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWaitRelayProxyInterrupted(t *testing.T) {
	child := exec.CommandContext(t.Context(), "bash", "-c", "read -r release")
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	fd, err := unix.PidfdOpen(child.Process.Pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()

	// Notify acknowledges delivery of a real signal to the polling OS thread.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, unix.SIGUSR1)
	defer signal.Stop(signals)
	thread := make(chan int)
	finished := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		thread <- unix.Gettid()
		finished <- waitRelayProxy(t.Context(), fd)
	}()
	tid := <-thread
	// Observe the actual kernel wait before interrupting it. The child cannot
	// exit until this test releases its stdin, so readiness cannot win the race.
	ctx, cancel := context.WithTimeout(t.Context(), relayProxyStopBudget)
	defer cancel()
	for {
		data, err := os.ReadFile(fmt.Sprintf("/proc/self/task/%d/syscall", tid))
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(data))
		if len(fields) > 0 && fields[0] == strconv.Itoa(unix.SYS_PPOLL) {
			break
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("wait for thread to enter poll: %v", err)
		}
		runtime.Gosched()
	}
	if err := unix.Tgkill(os.Getpid(), tid, unix.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-signals:
	case <-ctx.Done():
		t.Fatal("signal was not delivered to polling thread")
	}
	if _, err := fmt.Fprintln(input, "release"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("wait after signal interruption: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("wait did not observe child exit")
	}
}

func TestWaitRelayProxyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitRelayProxy(ctx, -1); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait with canceled context: %v", err)
	}
}

func TestWaitRelayProxyInterruptedDeadline(t *testing.T) {
	// Our own process cannot exit while waiting on its pidfd.
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, unix.SIGUSR1)
	defer signal.Stop(signals)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	tid := unix.Gettid()
	// Repeated real interruptions must not reset the shutdown budget. The outer
	// context bounds a defective wait that restarts the entire timeout each time.
	ctx, cancel := context.WithTimeout(t.Context(), 2*relayProxyStopBudget)
	defer cancel()
	senderDone := make(chan error, 1)
	go func() {
		const signalInterval = 10 * time.Millisecond
		ticker := time.NewTicker(signalInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				senderDone <- nil
				return
			case <-ticker.C:
				if err := unix.Tgkill(os.Getpid(), tid, unix.SIGUSR1); err != nil {
					senderDone <- err
					return
				}
			}
		}
	}()
	err = waitRelayProxy(ctx, fd)
	cancel()
	if sendErr := <-senderDone; sendErr != nil {
		t.Fatal(sendErr)
	}
	if err == nil || err.Error() != "owned relay proxy did not stop before its deadline" {
		t.Fatalf("wait with repeated signal interruptions: %v", err)
	}
	select {
	case <-signals:
	default:
		t.Fatal("no interruption signal was delivered during wait")
	}
}
