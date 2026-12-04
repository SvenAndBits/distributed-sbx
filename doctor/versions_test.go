package doctor_test

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Version skew is a failure here rather than a degradation, because node, hubd
// and the app deliberately keep no compatibility with each other's older
// releases: the protocol and the REST API break between versions and the old
// path is deleted. Two versions on one machine is an installation that does not
// work.
func TestTwoVersionsOnOneMachine(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Node, "7.2.0")
	f.installs(setup.Hub, "7.1.0")

	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}

	got := result(t, f.check(), "install.version-skew")
	wantStatus(t, got, doctor.Fail)

	for _, version := range []string{"7.2.0", "7.1.0"} {
		if !strings.Contains(got.Observed, version) {
			t.Errorf("the skew does not name %s: %s", version, got.Observed)
		}
	}

	// update moves every component to one release; it is the repair, and it
	// is not something fix applies.
	if got.Repair == nil || got.Repair.Command != "distributed-doctor update" || got.Repair.Apply != nil {
		t.Errorf("the skew does not point at update: %+v", got.Repair)
	}
}

func TestOneVersionEverywhere(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Node, "7.2.0")
	f.installs(setup.Hub, "7.2.0")

	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}

	wantStatus(t, result(t, f.check(), "install.version-skew"), doctor.Pass)
}

// Somebody running what they just built is not a skew to be warned about on
// every run.
func TestACheckoutBuildIsNotASkew(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Node, "dev")
	f.installs(setup.Hub, "7.2.0")

	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}

	got := result(t, f.check(), "install.version-skew")
	wantStatus(t, got, doctor.Pass)

	if !strings.Contains(strings.Join(got.Evidence, " "), "checkout") {
		t.Errorf("the checkout build is not mentioned as excluded: %v", got.Evidence)
	}
}

// A binary that is there and will not run is not a skew either — it is a binary
// that did not run, and reporting it as a version problem sends an operator to
// upgrade the wrong thing.
func TestABinaryThatWillNotSayWhatItIs(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Node, "7.2.0")

	path := f.installs(setup.Hub, "")
	delete(f.answers, path+" --version")

	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}

	report := f.check()

	got := result(t, report, "hubd.version")
	wantStatus(t, got, doctor.Warn)
	wantStatus(t, result(t, report, "install.version-skew"), doctor.Pass)

	// And the way back is through whatever owns the file, not a verb this
	// binary does not have.
	if got.Repair == nil {
		t.Fatal("a binary that will not run proposes no repair")
	}
	if strings.Contains(got.Repair.Command, "distributed-doctor") {
		t.Errorf("the repair names a verb this binary does not have: %q", got.Repair.Command)
	}
}
