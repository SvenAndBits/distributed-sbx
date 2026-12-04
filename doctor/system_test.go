package doctor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The system-scope components, checked by this program run again as root.
//
// The child is recorded rather than run: what is under test here is the
// operator's half — which components it hands over, how it asks sudo, what it
// hands the child and what it makes of the answer. The child's own half is
// CheckSystem, exercised directly below.

// systemHub is a hub run by its own system user, beside the operator's node.
func systemHub(t *testing.T, f *fixture) {
	t.Helper()

	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.unit(setup.Hub, scope)
		f.turnedOn(setup.Hub, scope, scope == setup.System)
	}
	f.env(setup.Hub, setup.System, map[string]string{
		"DISTRIBUTED_DB":   filepath.Join(f.root, "hub.db"),
		"DISTRIBUTED_ADDR": hello(t, "7.2.0"),
	})
}

// self is this program, as the child is run.
func self(t *testing.T) string {
	t.Helper()

	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	return path
}

// childSays arranges what the privileged child answers.
func childSays(t *testing.T, f *fixture, line string, report doctor.Report) {
	t.Helper()

	said, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	f.says(line, string(said))
}

func TestTheChildsFindingsReplaceWhatTheOperatorCouldSee(t *testing.T) {
	f := newFixture(t)
	systemHub(t, f)
	line := "sudo -n " + self(t) + " check-system --json"
	childSays(t, f, line, doctor.Report{
		Installations: []doctor.Installation{{
			Component: doctor.Hubd, Present: true, Version: "7.2.0",
			Service: &doctor.Service{Active: setup.System, Env: map[string]string{"DISTRIBUTED_DB": "/var/lib/hub.db"}},
			Runtime: &doctor.Runtime{Running: true, Version: "7.2.0", Address: "127.0.0.1:29300"},
		}},
		Results: []doctor.Result{{
			Check: "hubd.database.schema", Component: doctor.Hubd, Status: doctor.Pass,
			Observed: "The database is at the schema this hub knows.", Expected: "it is",
		}},
	})

	report := f.check()
	if !f.ran(line) {
		t.Fatalf("the child was not run as %q; the machine was asked %v", line, f.asked)
	}
	wantStatus(t, result(t, report, "hubd.database.schema"), doctor.Pass)
	for _, found := range report.Installations {
		if found.Component == doctor.Hubd && (found.Runtime == nil || found.Service.Env["DISTRIBUTED_DB"] != "/var/lib/hub.db") {
			t.Errorf("the hub's installation is the operator's view, not the child's: %+v", found)
		}
	}

	// The operator's own node is checked as the operator, and nothing about
	// the system hub is answered from this side as well.
	wantStatus(t, result(t, report, "node.service.scope"), doctor.Pass)
	for _, found := range report.Results {
		if found.Component == doctor.Hubd && found.Check != "hubd.database.schema" && found.Check != "hubd.version" {
			t.Errorf("%s was answered by the operator's process too: %s", found.Check, found.Observed)
		}
	}
}

func TestWithATerminalTheChildIsAskedForWithTheReason(t *testing.T) {
	f := newFixture(t)
	f.terminal = true
	systemHub(t, f)
	asking := "sudo -v -p distributed-doctor needs root to read the hub's database.\n[sudo] password for %p: "
	f.says(asking, "")
	line := "sudo -n " + self(t) + " check-system --json"
	childSays(t, f, line, doctor.Report{})

	f.check()
	if !f.ran(asking) || !f.ran(line) {
		t.Errorf("sudo was not asked with the reason; the machine was asked %v", f.asked)
	}
}

// With no terminal and nothing cached, sudo -n refuses. What needed root is
// said to be unchecked, and the run still exits on what it did check.
func TestWhenTheChildCannotRunItsComponentsAreNotChecked(t *testing.T) {
	f := newFixture(t)
	systemHub(t, f)
	f.fails("sudo -n -v", "sudo: a password is required")

	report := f.check()
	got := result(t, report, "hubd.privileged")
	wantStatus(t, got, doctor.Skip)
	if !strings.Contains(got.Observed, "no terminal") {
		t.Errorf("the skip does not say why: %s", got.Observed)
	}
	if _, answered := report.Find("hubd.database.schema"); answered {
		t.Error("the database was answered without root")
	}
}

func TestPassesAndSkipsAloneArePass(t *testing.T) {
	report := doctor.Report{Results: []doctor.Result{
		{Check: "node.service.scope", Status: doctor.Pass},
		{Check: "hubd.privileged", Status: doctor.Skip},
	}}
	if report.Worst() != doctor.Pass {
		t.Errorf("passes and a skip conclude %s", report.Worst())
	}
}

// A system node's credential is root's, so the hub comparison runs in the
// child, and the password goes to it on stdin — never in its arguments.
func TestTheHubPasswordReachesTheChildOnItsStandardInput(t *testing.T) {
	const password = "correct-horse-battery-staple"

	f := newFixture(t)
	node(f, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	line := "sudo -n " + self(t) + " check-system --json --hub https://hub.example"
	childSays(t, f, line, doctor.Report{})

	report, err := doctor.CheckWithHub(t.Context(), f.machine(), doctor.Hub{URL: "https://hub.example", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.stdin[line]; got != password+"\n" {
		t.Errorf("the child was handed %q", got)
	}
	for _, asked := range f.asked {
		if strings.Contains(asked, password) {
			t.Errorf("the password is in a command line: %s", asked)
		}
	}
	if found, ok := report.Find("hub.reachable"); ok {
		t.Errorf("the operator's process asked the hub itself: %s", found.Observed)
	}
}

// The child's half: the system-scope components and nothing else.
func TestCheckSystemAnswersForTheSystemComponentsOnly(t *testing.T) {
	f := newFixture(t)
	root := 0
	f.uid = &root
	systemHub(t, f)

	report, err := doctor.CheckSystem(t.Context(), f.machine(), doctor.Hub{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Installations) != 1 || report.Installations[0].Component != doctor.Hubd {
		t.Fatalf("the child reported %+v", report.Installations)
	}
	wantStatus(t, result(t, report, "hubd.database.schema"), doctor.Pass)
	for _, found := range report.Results {
		if found.Component != doctor.Hubd {
			t.Errorf("the child answered %s, which is not a system component's", found.Check)
		}
	}
}

// Root cannot see the operator's user manager, so a node with both units on
// reads to the child as a system node. Only what was handed over is taken back:
// the operator's view of that node, which sees both, stands.
func TestOnlyWhatWasHandedOverIsTakenBack(t *testing.T) {
	f := newFixture(t)
	systemHub(t, f)
	f.turnedOn(setup.Node, setup.System, true)
	line := "sudo -n " + self(t) + " check-system --json"
	childSays(t, f, line, doctor.Report{
		Installations: []doctor.Installation{
			{Component: doctor.Node, Present: true, Service: &doctor.Service{Active: setup.System}},
			{
				Component: doctor.Hubd, Present: true,
				Service: &doctor.Service{Active: setup.System, Env: map[string]string{"DISTRIBUTED_DB": "/var/lib/hub.db"}},
			},
		},
		Results: []doctor.Result{
			{Check: "node.service.scope", Component: doctor.Node, Status: doctor.Pass, Observed: "one unit"},
			{
				Check: "hubd.database.schema", Component: doctor.Hubd, Status: doctor.Warn, Observed: "migrates",
				Repair: &doctor.Repair{What: "back it up", NeedsPrivilege: true, Remedy: doctor.BackUpDatabase},
			},
		},
	})

	report := f.check()
	wantStatus(t, result(t, report, "node.service.scope"), doctor.Fail)
	for _, found := range report.Results {
		if found.Component == doctor.Node && found.Observed == "one unit" {
			t.Error("the child's view of a node it was not handed was taken")
		}
	}
	// The child's repair is one this process carries out, from its name.
	if got := result(t, report, "hubd.database.schema"); got.Repair == nil || got.Repair.Apply == nil ||
		got.Repair.Fix != "backs it up" {
		t.Errorf("a repair from the child is not one fix makes: %+v", got.Repair)
	}
	for _, found := range report.Installations {
		if found.Component == doctor.Node && found.Service.Active != "" {
			t.Errorf("the node's installation is the child's: %+v", found.Service)
		}
	}
}

// Only sudo's own refusal is a skip. A child that ran and failed is this
// command going wrong, and says so rather than passing as "not checked".
func TestAChildThatFailsIsTrouble(t *testing.T) {
	f := newFixture(t)
	systemHub(t, f)
	line := "sudo -n " + self(t) + " check-system --json"
	f.fails(line, "distributed-doctor: check this machine: broken")
	f.codes = map[string]int{line: 3}

	if _, err := doctor.Check(t.Context(), f.machine()); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("a failed child is not trouble that names why: %v", err)
	}
}

// A child that answered with something other than a report is trouble too.
func TestAChildThatAnswersNonsenseIsTrouble(t *testing.T) {
	f := newFixture(t)
	systemHub(t, f)
	f.says("sudo -n "+self(t)+" check-system --json", "not a report")

	if _, err := doctor.Check(t.Context(), f.machine()); err == nil {
		t.Error("an unreadable answer from the child passed as a report")
	}
}

// The hub comparison went to the child with the system node's credential, so
// when sudo refuses, it is not checked either — rather than quietly absent.
func TestTheHubComparisonIsNotCheckedWhenItsChildIsRefused(t *testing.T) {
	f := newFixture(t)
	node(f, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.fails("sudo -n -v", "sudo: a password is required")

	report, err := doctor.CheckWithHub(t.Context(), f.machine(), doctor.Hub{URL: "https://hub.example", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, result(t, report, "node.privileged"), doctor.Skip)
	got := result(t, report, "hub.privileged")
	wantStatus(t, got, doctor.Skip)
	if !strings.Contains(got.Observed, "sudo: a password is required") {
		t.Errorf("the skip does not carry sudo's own words: %s", got.Observed)
	}
}

// A component handed over that the child did not answer for was not checked,
// and neither was the hub comparison that went with the node.
func TestAComponentTheChildDidNotAnswerForIsNotChecked(t *testing.T) {
	f := newFixture(t)
	systemHub(t, f)
	childSays(t, f, "sudo -n "+self(t)+" check-system --json", doctor.Report{})

	wantStatus(t, result(t, f.check(), "hubd.privileged"), doctor.Skip)

	f = newFixture(t)
	node(f, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	childSays(t, f, "sudo -n "+self(t)+" check-system --json --hub https://hub.example", doctor.Report{})

	report, err := doctor.CheckWithHub(t.Context(), f.machine(), doctor.Hub{URL: "https://hub.example", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, result(t, report, "node.privileged"), doctor.Skip)
	wantStatus(t, result(t, report, "hub.privileged"), doctor.Skip)
}

// At a terminal, a declined or wrong password is sudo refusing too: nothing
// ran, so nothing was checked.
func TestADeclinedPasswordIsNotChecked(t *testing.T) {
	f := newFixture(t)
	f.terminal = true
	systemHub(t, f)
	f.fails("sudo -v -p distributed-doctor needs root to read the hub's database.\n[sudo] password for %p: ",
		"sudo: 3 incorrect password attempts")

	got := result(t, f.check(), "hubd.privileged")
	wantStatus(t, got, doctor.Skip)
	for _, asked := range f.asked {
		if strings.Contains(asked, "check-system") {
			t.Errorf("the child ran without a credential: %s", asked)
		}
	}
}

// Once sudo has said yes, a child that fails is the child's failure, whatever
// its exit status — never a refusal.
func TestAChildFailingWithOneIsNotARefusal(t *testing.T) {
	f := newFixture(t)
	systemHub(t, f)
	f.fails("sudo -n "+self(t)+" check-system --json", "something went wrong")

	if _, err := doctor.Check(t.Context(), f.machine()); err == nil {
		t.Error("a child that ran and failed was taken for sudo refusing")
	}
}
