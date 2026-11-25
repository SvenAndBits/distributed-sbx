//go:build linux

package pty_test

import (
	"fmt"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	creack "github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// Adapted from creack/pty#216. Before #215, stack shrinking could move the
// TIOCGPTN output after its pointer had been converted to uintptr. Open then
// returned /dev/pts/0 instead of the master's slave, causing TIOCSCTTY EPERM.
func TestPTYMasterAndSlaveStayPairedUnderGC(t *testing.T) {
	// Keep a terminal allocated so a lost index write cannot pass by returning 0.
	master, slave, err := creack.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slave.Close(); _ = master.Close() }()

	const (
		workers        = 8
		stressDuration = 3 * time.Second
		stackDepth     = 2000
	)
	var stop atomic.Bool
	var iterations atomic.Int64
	var gc sync.WaitGroup
	gc.Add(1)
	go func() {
		defer gc.Done()
		for !stop.Load() {
			runtime.GC()
		}
	}()
	defer func() { stop.Store(true); gc.Wait() }()

	results := make(chan error, workers)
	deadline := time.Now().Add(stressDuration)
	for range workers {
		go func() {
			for time.Now().Before(deadline) && !stop.Load() {
				growPTYStack(stackDepth)
				iterations.Add(1)
				if err := checkPTYPair(); err != nil {
					stop.Store(true)
					results <- err
					return
				}
			}
			results <- nil
		}()
	}
	for range workers {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if iterations.Load() == 0 {
		t.Fatal("no PTY pairs checked under GC pressure")
	}
	t.Logf("checked %d PTY pairs under GC pressure", iterations.Load())
}

func checkPTYPair() error {
	master, slave, err := creack.Open()
	if err != nil {
		return fmt.Errorf("open PTY: %w", err)
	}
	defer func() { _ = slave.Close(); _ = master.Close() }()
	index, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		return fmt.Errorf("read master index: %w", err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(int(slave.Fd()), &stat); err != nil {
		return fmt.Errorf("stat slave: %w", err)
	}
	want := "/dev/pts/" + strconv.Itoa(index)
	if slave.Name() != want || unix.Minor(stat.Rdev) != uint32(index) {
		return fmt.Errorf("master index %d, slave %s, device index %d", index, slave.Name(), unix.Minor(stat.Rdev))
	}
	return nil
}

// Leave a large stack available for GC to shrink while Open runs.
//
//go:noinline
func growPTYStack(depth int) byte {
	var pad [8]byte
	pad[depth&7] = byte(depth)
	if depth > 0 {
		pad[0] += growPTYStack(depth - 1)
	}
	return pad[depth&7]
}
