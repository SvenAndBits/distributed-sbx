package vm

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// TestOneTopicDoesNotInterleave runs many operations on one topic at once and
// records an enter and a leave for each. Serialised, the probe reads
// enter/leave/enter/leave…; an interleave puts two enters next to each other.
func TestOneTopicDoesNotInterleave(t *testing.T) {
	locks := newTopicLocks()

	const workers = 8
	var (
		mu    sync.Mutex
		probe []string
		wg    sync.WaitGroup
	)
	// Every worker waits on the same start signal, so they contend rather than
	// arriving one after another and passing for the wrong reason.
	start := make(chan struct{})

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start

			release, err := locks.acquire(t.Context(), "tpc_01HZ")
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			defer release()

			mu.Lock()
			probe = append(probe, "enter")
			mu.Unlock()

			mu.Lock()
			probe = append(probe, "leave")
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()

	if len(probe) != 2*workers {
		t.Fatalf("probe has %d entries, want %d", len(probe), 2*workers)
	}
	for i, entry := range probe {
		want := "enter"
		if i%2 == 1 {
			want = "leave"
		}
		if entry != want {
			t.Fatalf("probe[%d] = %q, want %q — two operations on one topic interleaved: %v", i, entry, want, probe)
		}
	}
}

// TestOtherTopicsDoNotWait holds one topic and takes another, which would
// deadlock the test if the lock were global rather than per topic.
func TestOtherTopicsDoNotWait(t *testing.T) {
	locks := newTopicLocks()

	release, err := locks.acquire(t.Context(), "tpc_01HZ")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	releaseOther, err := locks.acquire(t.Context(), "tpc_01J0")
	if err != nil {
		t.Fatalf("acquire of another topic: %v", err)
	}
	releaseOther()
}

// TestWaitingIsCancellable — every operation behind this lock is minutes of
// hypervisor work, and a caller that has given up must get its error back
// instead of blocking on one.
func TestWaitingIsCancellable(t *testing.T) {
	locks := newTopicLocks()

	release, err := locks.acquire(t.Context(), "tpc_01HZ")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := locks.acquire(ctx, "tpc_01HZ"); !errors.Is(err, context.Canceled) {
		t.Fatalf("acquire on a cancelled context = %v, want context.Canceled", err)
	}
}

// TestReleasingLetsTheNextOneIn is the other half of cancellation: a lock a
// cancelled waiter never took is a lock nobody can take again.
func TestReleasingLetsTheNextOneIn(t *testing.T) {
	locks := newTopicLocks()

	release, err := locks.acquire(t.Context(), "tpc_01HZ")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := locks.acquire(ctx, "tpc_01HZ"); err == nil {
		t.Fatal("acquire on a cancelled context took the lock")
	}
	release()

	again, err := locks.acquire(t.Context(), "tpc_01HZ")
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	again()
}
