package node

import (
	"strings"
	"testing"
)

func TestCheckoutReadRetirementFencesLateAcquisition(t *testing.T) {
	n, _, _, command, _ := cacheFixture(t, nil)
	for _, acquired := range []bool{false, true} {
		operation := "released-before-read"
		if acquired {
			operation = "released-after-read"
			if err := n.BeginCheckoutRead(operation, command.Dir); err != nil {
				t.Fatal(err)
			}
		}
		n.EndCheckoutRead(operation)
		n.EndCheckoutRead(operation)
		if err := n.BeginCheckoutRead(operation, command.Dir); err == nil || !strings.Contains(err.Error(), "canceled") {
			t.Fatalf("retired %s read = %v", operation, err)
		}
		if release, err := n.takeCheckoutRead(operation); err == nil || release != nil {
			t.Fatalf("retired %s transfer = %v, release present=%v", operation, err, release != nil)
		}
		if !n.checkoutLock(command.Dir).TryLock() {
			t.Fatalf("retired %s retained a shared lock", operation)
		}
		n.checkoutLock(command.Dir).Unlock()
	}
	if release, err := n.takeCheckoutRead("direct-preparation"); err != nil || release != nil {
		t.Fatalf("direct preparation = %v, release present=%v", err, release != nil)
	}
	failure := ""
	n.prepareSandbox(t.Context(), "topic", command.Dir, &sandboxPrep{
		project:          command.Project,
		vaultOperationID: "released-before-read",
		fail:             func(message string) { failure = message },
	})
	if !strings.Contains(failure, "checkout read operation was canceled") {
		t.Fatalf("late preparation did not fail at the checkout boundary: %q", failure)
	}
}

func TestCheckoutReadRetirementWaitsForPreparationAndSurvivesFinish(t *testing.T) {
	n, _, _, command, _ := cacheFixture(t, nil)
	if err := n.BeginCheckoutRead("preparing", command.Dir); err != nil {
		t.Fatal(err)
	}
	finish, err := n.takeCheckoutRead("preparing")
	if err != nil || finish == nil {
		t.Fatalf("transfer = %v", err)
	}
	n.EndCheckoutRead("preparing")
	n.EndCheckoutRead("preparing")
	if n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("retirement unlocked an active preparation")
	}
	finish()
	n.EndCheckoutRead("preparing")
	n.EndCheckoutRead("preparing")
	if !n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("finished preparation retained its shared lock")
	}
	n.checkoutLock(command.Dir).Unlock()
	if err := n.BeginCheckoutRead("preparing", command.Dir); err == nil {
		t.Fatal("finished operation admitted a late read")
	}
	if release, err := n.takeCheckoutRead("preparing"); err == nil || release != nil {
		t.Fatal("finished operation admitted a late preparation")
	}
}

func TestCheckoutReadFailurePreservesConcurrentSuccessfulInterval(t *testing.T) {
	for _, failureFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "success-first", true: "failure-first"}[failureFirst], func(t *testing.T) {
			n, _, _, command, _ := cacheFixture(t, nil)
			for range 2 {
				if err := n.beginCheckoutRead("parallel", command.Dir, "topic", true); err != nil {
					t.Fatal(err)
				}
			}
			if n.finishCheckoutFile("parallel", failureFirst) {
				t.Fatal("first reader failure retired its operation")
			}
			if n.checkoutLock(command.Dir).TryLock() {
				t.Fatal("first reader released a concurrent read")
			}
			if n.finishCheckoutFile("parallel", !failureFirst) {
				t.Fatal("parallel failure retired the successful read")
			}
			if n.checkoutLock(command.Dir).TryLock() {
				t.Fatal("failed reader released a successful interval")
			}
			finish, err := n.takeCheckoutRead("parallel")
			if err != nil || finish == nil {
				t.Fatalf("successful interval was not transferable: %v", err)
			}
			finish()
			n.EndCheckoutRead("parallel")
			if !n.checkoutLock(command.Dir).TryLock() {
				t.Fatal("finished preparation retained its lock")
			}
			n.checkoutLock(command.Dir).Unlock()
		})
	}
}

func TestCheckoutReadFailedReadersRemainRetryableUnlessExplicitlyRetired(t *testing.T) {
	for _, retired := range []bool{false, true} {
		t.Run(map[bool]string{false: "retryable", true: "retired"}[retired], func(t *testing.T) {
			n, _, _, command, _ := cacheFixture(t, nil)
			for range 2 {
				if err := n.beginCheckoutRead("failed", command.Dir, "topic", true); err != nil {
					t.Fatal(err)
				}
			}
			if retired {
				n.EndCheckoutRead("failed")
			}
			if got := n.finishCheckoutFile("failed", true); got != retired {
				t.Fatalf("first reader retired = %v, want %v", got, retired)
			}
			if n.checkoutLock(command.Dir).TryLock() {
				t.Fatal("first failure released the second reader")
			}
			if got := n.finishCheckoutFile("failed", true); got != retired {
				t.Fatalf("last reader retired = %v, want %v", got, retired)
			}
			if !n.checkoutLock(command.Dir).TryLock() {
				t.Fatal("all failed readers retained the shared lock")
			}
			n.checkoutLock(command.Dir).Unlock()
			err := n.beginCheckoutRead("failed", command.Dir, "topic", true)
			if (err != nil) != retired {
				t.Fatalf("retry after retired=%v: %v", retired, err)
			}
			if !retired {
				n.finishCheckoutFile("failed", false)
			}
			n.EndCheckoutRead("failed")
		})
	}
}
