package vm

import (
	"strings"
	"testing"
)

// The cap refuses the start beyond it, loudly and with the cap identified —
// SBX-17's capacity refusal, at the seam every VM start goes through.
func TestTheCapRefusesTheStartBeyondIt(t *testing.T) {
	t.Parallel()

	guard := &runningCap{}
	guard.limit(2)

	if err := guard.admit("tpc_1"); err != nil {
		t.Fatalf("first admit: %v", err)
	}
	if err := guard.admit("tpc_2"); err != nil {
		t.Fatalf("second admit: %v", err)
	}

	err := guard.admit("tpc_3")
	if err == nil {
		t.Fatal("the third start was admitted past a cap of 2")
	}
	for _, want := range []string{"at most 2 sandboxes", "--sandbox-max-vms", "stop or archive one"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
}

// A topic replacing its own VM — a soft reset, a resume — takes no extra
// room, and a released slot admits the next topic.
func TestSlotsAreReusedNotLeaked(t *testing.T) {
	t.Parallel()

	guard := &runningCap{}
	guard.limit(1)

	if err := guard.admit("tpc_1"); err != nil {
		t.Fatalf("admit: %v", err)
	}
	// Re-admitting the holder is its own slot, not a second one.
	if err := guard.admit("tpc_1"); err != nil {
		t.Fatalf("re-admit of the holder: %v", err)
	}
	if err := guard.admit("tpc_2"); err == nil {
		t.Fatal("a second topic was admitted past a cap of 1")
	}

	guard.release("tpc_1")
	if err := guard.admit("tpc_2"); err != nil {
		t.Fatalf("admit after release: %v", err)
	}
}

// Reconcile's note never refuses: VMs that survived a restart are already
// running, and they still count against the cap for the next start.
func TestNoteCountsWithoutRefusing(t *testing.T) {
	t.Parallel()

	guard := &runningCap{}
	guard.limit(1)

	guard.note("tpc_survivor")
	guard.note("tpc_survivor2")

	if err := guard.admit("tpc_new"); err == nil {
		t.Fatal("a start was admitted while reattached VMs already fill the cap")
	}
}

// An unconfigured cap bounds nothing — zero is unlimited, never "none".
func TestZeroIsUnlimited(t *testing.T) {
	t.Parallel()

	guard := &runningCap{}
	for _, topic := range []string{"a", "b", "c", "d", "e", "f"} {
		if err := guard.admit(topic); err != nil {
			t.Fatalf("admit %s with no cap set: %v", topic, err)
		}
	}
}
