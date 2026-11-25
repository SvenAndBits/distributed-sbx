package pty

import (
	"slices"
	"testing"
)

// What a freeze hands on to the kill.
//
// Inside the package rather than beside it, because the thing worth pinning is
// not observable from outside: `freeze` returns the union of every round rather
// than the last read, and the difference only shows for a process that was
// stopped in one round and gone from the next.
//
// That happens for real, and it is why the union exists. `stop` walks a list one
// signal at a time, so a process can exit part-way through it — taking its own
// setsid'd children out of every later read, while those children have already
// been stopped by this. Returned as the last read, they would be left frozen and
// alive: killed by nothing, confirmed by nothing, and reported to nobody. The
// race that produces them cannot be arranged from a test without a seam invented
// for the purpose, so what is asserted here is the property that makes it safe.
func TestTheFreezeHandsOnEverythingItStopped(t *testing.T) {
	root := 100
	held := map[int]Proc{
		// The root, and a child of it that both reads saw.
		root: {PID: root, PPID: 1, Command: "/bin/sh -l"},
		300:  {PID: 300, PPID: root, Command: "pnpm dev"},
		// A process seen and stopped in the first round only: its parent exited
		// while the signals were going out, and it is nobody's descendant now.
		200: {PID: 200, PPID: 199, Command: "node .../vite"},
	}

	found := collected(held, root)

	if len(found) != 3 {
		t.Fatalf("collected %d of 3: %+v", len(found), found)
	}
	// The root first, because that is what a tree is read as everywhere else
	// here, and by pid after it so an error naming survivors reads the same way
	// twice running.
	if got := []int{found[0].PID, found[1].PID, found[2].PID}; !slices.Equal(got, []int{100, 200, 300}) {
		t.Errorf("order = %v, want the root then 200, 300", got)
	}
	if found[0].Command != "/bin/sh -l" {
		t.Errorf("the root is %+v, want the shell as the table described it", found[0])
	}
}

// A root gone from the table still occupies the first entry of the collected
// list. It has no live identity to signal; the caller still waits on its child.
func TestTheFreezeKeepsTheRootEvenWhenTheTableLostIt(t *testing.T) {
	found := collected(map[int]Proc{200: {PID: 200, PPID: 1, Command: "sleep 300"}}, 100)

	if len(found) != 2 || found[0].PID != 100 {
		t.Fatalf("collected %+v, want the root 100 first", found)
	}
}
