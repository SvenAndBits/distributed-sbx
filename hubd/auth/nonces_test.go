package auth

import (
	"testing"
	"time"
)

// These are in the package rather than beside it because what is worth
// asserting about a nonce is that it stops working, and waiting thirty real
// seconds to find out is not a test — it is a delay with an assertion at the
// end. The clock is the one thing here that is faked, and it is faked because
// the alternative is to test the wall clock.

func TestATicketWorksOnceForTheNodeItNames(t *testing.T) {
	t.Parallel()

	tickets := NewTickets()

	ticket, err := tickets.Issue("nod_1")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	other, err := tickets.Issue("nod_1")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if tickets.Spend(other, "nod_2") {
		t.Fatal("a ticket for one node was accepted for another")
	}

	if !tickets.Spend(ticket, "nod_1") {
		t.Fatal("a fresh ticket was refused for the node it names")
	}
	if tickets.Spend(ticket, "nod_1") {
		t.Fatal("a ticket was accepted twice")
	}
}

func TestATicketRefusedForTheWrongNodeIsSpentAnyway(t *testing.T) {
	t.Parallel()

	tickets := NewTickets()

	ticket, err := tickets.Issue("nod_1")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	// Answering with the wrong node is still an answer. A ticket that survived
	// being guessed at would be one an attacker could keep guessing at.
	tickets.Spend(ticket, "nod_2")

	if tickets.Spend(ticket, "nod_1") {
		t.Fatal("a ticket survived being spent on the wrong node")
	}
}

func TestATicketExpires(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 29, 12, 0, 0, 0, time.UTC)
	tickets := NewTickets()
	tickets.nonces.now = func() time.Time { return now }

	ticket, err := tickets.Issue("nod_1")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	now = now.Add(TicketLifetime + time.Millisecond)

	if tickets.Spend(ticket, "nod_1") {
		t.Fatal("a ticket outlived its lifetime")
	}
}

func TestAnUnknownTicketIsRefused(t *testing.T) {
	t.Parallel()

	tickets := NewTickets()

	if tickets.Spend("", "nod_1") {
		t.Fatal("an empty ticket was accepted")
	}
	if tickets.Spend("00000000", "nod_1") {
		t.Fatal("a ticket nobody issued was accepted")
	}
}

func TestExpiredNoncesAreSweptAsOthersAreSpent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 29, 12, 0, 0, 0, time.UTC)
	issued := newNonces[string](time.Minute)
	issued.now = func() time.Time { return now }

	issued.issue("stale", "nod_1")
	now = now.Add(2 * time.Minute)
	issued.issue("fresh", "nod_2")

	if _, ok := issued.spend("fresh"); !ok {
		t.Fatal("a fresh nonce was refused")
	}

	// Nothing sweeps this but a spend, so a hub whose login screen is opened and
	// abandoned all day must not be a hub that accumulates a challenge per visit.
	if len(issued.issued) != 0 {
		t.Fatalf("%d nonces left, want the expired one swept as the fresh one was spent",
			len(issued.issued))
	}
}
