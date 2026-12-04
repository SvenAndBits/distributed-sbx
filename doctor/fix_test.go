package doctor_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Applying repairs, against the fixture's machine.
//
// Every test here ends by reading the machine back, not the outcomes: Fix
// answers "is it fixed" with the report from afterwards, and a test that
// trusted an outcome saying "applied" would be trusting the thing under test
// to grade itself.

// fixed plans a fix of the fixture's findings, restricted to only when it
// names any, carries it out, and returns what it did and found.
func fixed(t *testing.T, f *fixture, only []string, options doctor.Options) doctor.Fixed {
	t.Helper()

	result, err := doctor.Fix(t.Context(), f.machine(), doctor.PlanFix(f.check(), only), options)
	if err != nil {
		t.Fatalf("fix: %v", err)
	}

	return result
}

// agreed is a run whose plan was agreed to, with nobody to answer questions.
func agreed() doctor.Options {
	return doctor.Options{Confirm: func(doctor.FixPlan) bool { return true }}
}

// outcome is what happened to the step answering one check, failing the test
// when it was not in the run at all.
func outcome(t *testing.T, fixed doctor.Fixed, check string) doctor.Outcome {
	t.Helper()

	for _, o := range fixed.Outcomes {
		if slices.Contains(o.Checks, check) {
			return o
		}
	}

	t.Fatalf("%s was not in the fix run at all: %+v", check, fixed.Outcomes)

	return doctor.Outcome{}
}

// count is how many times the machine was asked to run this exact line.
func (f *fixture) count(line string) int {
	n := 0
	for _, asked := range f.asked {
		if asked == line {
			n++
		}
	}

	return n
}

// The mechanical repair with no cost: a directory that is not there is made,
// and the finding goes away.
func TestAMissingProjectDirectoryIsMade(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "srv", "projects")
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": dir})

	wantStatus(t, result(t, f.check(), "node.config.project-dir"), doctor.Fail)

	got := fixed(t, f, []string{"node.config.project-dir"}, agreed())
	if o := outcome(t, got, "node.config.project-dir"); o.Did != doctor.Applied || o.Why != dir+" created" {
		t.Fatalf("the directory was not made: %s %s", o.Did, o.Why)
	}

	// The machine, not the outcome: the finding has to be gone.
	wantStatus(t, result(t, got.After, "node.config.project-dir"), doctor.Pass)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("%s is not a directory afterwards: %v", dir, err)
	}
}

// A backup is a copy to a name that does not exist yet. A second run keeps the
// first rather than writing over it.
func TestADatabaseIsBackedUpBeforeAMigrationAndNeverOverwritten(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	database(t, path, store.SchemaVersion()-1)

	got := fixed(t, f, []string{"hubd.database.schema"}, agreed())
	if o := outcome(t, got, "hubd.database.schema"); o.Did != doctor.Applied {
		t.Fatalf("the backup was not taken: %s %s", o.Did, o.Why)
	}

	// Read back through the driver rather than compared byte for byte: the
	// backup is a rebuilt database with the same contents, not a copy of the
	// file, and a byte comparison passed only while it was the latter.
	backup := path + ".before-" + strconv.Itoa(store.SchemaVersion())
	if version := schemaOf(t, backup); version != store.SchemaVersion()-1 {
		t.Errorf("the backup is at schema %d, want %d", version, store.SchemaVersion()-1)
	}
	first, err := os.Stat(backup)
	if err != nil {
		t.Fatal(err)
	}

	// Run again: the finding still stands (the migration has not happened),
	// and the first backup is the one left there.
	again := fixed(t, f, []string{"hubd.database.schema"}, agreed())
	if o := outcome(t, again, "hubd.database.schema"); o.Did != doctor.Applied {
		t.Errorf("a second run did not keep the first backup: %s %s", o.Did, o.Why)
	}
	if second, err := os.Stat(backup); err != nil || !os.SameFile(first, second) || !second.ModTime().Equal(first.ModTime()) {
		t.Errorf("the first backup was replaced: %v", err)
	}
}

// Nothing is done without a yes, and the yes is asked once, for the whole
// plan — including the step that ends running terminals.
func TestTheWholePlanIsAgreedToOnce(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "srv", "projects")
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": dir,
		"DISTRIBUTED_ADDR":        "127.0.0.1:29777",
	})
	f.write(filepath.Join(f.home, ".distributed", "credentials.json"),
		`{"version":1,"hub":"wss://hub.example/enroll","nodeId":"nod_abc","credential":"ndc_secret"}`)
	running := listenerMismatch()
	running.Version = "7.1.0"
	serves(t, f, running)
	const restart = "systemctl --user restart distributed-node"
	f.says(restart, "")

	// Nobody to ask: nothing is done.
	unattended := fixed(t, f, nil, doctor.Options{})
	if len(unattended.Outcomes) != 0 || f.ran(restart) {
		t.Errorf("a run nobody agreed to did something: %+v", unattended.Outcomes)
	}
	if len(unattended.Plan.Steps) != 2 {
		t.Fatalf("the plan is %+v, want the directory and one restart", unattended.Plan.Steps)
	}

	// A no: nothing is done either.
	refused := fixed(t, f, nil, doctor.Options{Confirm: func(doctor.FixPlan) bool { return false }})
	if len(refused.Outcomes) != 0 || f.ran(restart) {
		t.Errorf("a refused plan was carried out: %+v", refused.Outcomes)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the directory was made after the operator said no")
	}

	// A yes: asked once, and the two findings a restart answers are one
	// restart.
	asked := 0
	confirmed := fixed(t, f, nil, doctor.Options{Confirm: func(plan doctor.FixPlan) bool {
		asked++

		return true
	}})
	if asked != 1 {
		t.Errorf("the operator was asked %d times", asked)
	}
	for _, check := range []string{"node.runtime.listener", "node.runtime.version", "node.config.project-dir"} {
		if o := outcome(t, confirmed, check); o.Did != doctor.Applied {
			t.Errorf("%s was not repaired: %s %s", check, o.Did, o.Why)
		}
	}
	if n := f.count(restart); n != 1 {
		t.Errorf("the node was restarted %d times", n)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the directory was not made: %v", err)
	}
}

// With nobody to answer — --yes and no terminal — what asks nothing is done
// and what asks is left.
func TestWithNobodyToAnswerOnlyWhatAsksNothingIsDone(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "srv", "projects")
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": dir})
	serves(t, f, diag.Report{Version: "7.2.0", StartedAt: time.Now(), Listener: "127.0.0.1:29777"})

	got := fixed(t, f, nil, agreed())
	if o := outcome(t, got, "node.config.project-dir"); o.Did != doctor.Applied {
		t.Errorf("the directory was not made: %s %s", o.Did, o.Why)
	}
	if o := outcome(t, got, "node.hub.enrolled"); o.Did != doctor.Skipped || !slices.Contains(o.Checks, "node.runtime.connection") {
		t.Errorf("enrolling, which asks, was not left: %+v", o)
	}
	for _, line := range f.asked {
		if strings.Contains(line, " enroll") {
			t.Errorf("the node was enrolled with nothing to enrol it with: %s", line)
		}
	}
	wantStatus(t, result(t, got.After, "node.config.project-dir"), doctor.Pass)
}

// The answer is what the repair carries out: where checkouts go, read with ~
// as the operator's home, is made and handed to the node's own setup.
func TestTheAnswerReachesTheRepair(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{})
	serves(t, f, diag.Report{Version: "7.2.0", StartedAt: time.Now(), Listener: "127.0.0.1:29777"})
	dir := filepath.Join(f.home, "work")
	setupLine := filepath.Join(f.root, "usr", "bin", "distributed-node") + " setup --service user --project-dir " + dir
	f.says(setupLine, "")

	plan := doctor.PlanFix(f.check(), []string{"node.config.project-dir"})
	if len(plan.Steps) != 1 || plan.Steps[0].Repair.Ask == nil {
		t.Fatalf("an unset directory is not a question: %+v", plan)
	}
	question := *plan.Steps[0].Repair.Ask
	if question.Kind != ask.Value || question.Validate("work") == nil || question.Validate("~/work") != nil {
		t.Errorf("the question accepts the wrong things: %+v", question)
	}

	got, err := doctor.Fix(t.Context(), f.machine(), plan, doctor.Options{
		Confirm: func(doctor.FixPlan) bool { return true },
		Answer:  func(ask.Question) (string, error) { return "~/work", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if o := outcome(t, got, "node.config.project-dir"); o.Did != doctor.Applied {
		t.Fatalf("the answered repair was not carried out: %s %s", o.Did, o.Why)
	}
	if !f.ran(setupLine) {
		t.Errorf("the node was not told where checkouts go; the machine was asked %v", f.asked)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("%s was not made: %v", dir, err)
	}
}

// Two node services on: the operator says which stays, the other is turned
// off in its own scope — through sudo for the system one — and the one kept is
// restarted and waited for.
func TestTheServiceThatStaysIsTheOneAnswered(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.turnedOn(setup.Node, setup.System, true)
	serves(t, f, diag.Report{Version: "7.2.0", StartedAt: time.Now(), Listener: "127.0.0.1:29777"})
	f.says("sudo -n systemctl disable --now distributed-node", "")
	f.says("systemctl --user restart distributed-node", "")

	got := fixed(t, f, nil, doctor.Options{
		Confirm: func(doctor.FixPlan) bool { return true },
		Answer: func(q ask.Question) (string, error) {
			if q.Kind != ask.Choice || len(q.Options) != 2 {
				t.Errorf("the question is %+v", q)
			}

			return string(setup.User), nil
		},
	})
	if o := outcome(t, got, "node.service.scope"); o.Did != doctor.Applied {
		t.Fatalf("the choice was not carried out: %s %s", o.Did, o.Why)
	}
	for _, line := range []string{"sudo -n systemctl disable --now distributed-node", "systemctl --user restart distributed-node"} {
		if !f.ran(line) {
			t.Errorf("%q was not run; the machine was asked %v", line, f.asked)
		}
	}
	if f.ran("systemctl --user disable --now distributed-node") {
		t.Error("the service the operator kept was turned off")
	}
}

// A system daemon's findings come from the privileged check, as JSON. Its
// repairs are made in the operator's process all the same, each privileged
// step a program run through sudo: the directory with install, the restart
// with systemctl, and the wait for the node with this program's own verb.
func TestASystemRepairFromTheChildGoesThroughSudo(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "var", "lib", "distributed", "projects")
	node(f, setup.System, map[string]string{})
	childSays(t, f, "sudo -n "+self(t)+" check-system --json", doctor.Report{
		Installations: []doctor.Installation{{
			Component: doctor.Node, Present: true, Version: "7.2.0",
			Service: &doctor.Service{Active: setup.System, Env: map[string]string{"DISTRIBUTED_PROJECT_DIR": dir}},
		}},
		Results: []doctor.Result{
			{
				Check: "node.config.project-dir", Component: doctor.Node, Status: doctor.Fail,
				Observed: "Its project directory does not exist.", Expected: "it does",
				Repair: &doctor.Repair{What: "create it", NeedsPrivilege: true, Remedy: doctor.MakeProjectDir},
			},
			{
				Check: "node.runtime.version", Component: doctor.Node, Status: doctor.Warn,
				Observed: "The node still runs 7.1.0.", Expected: "it runs 7.2.0",
				Repair: &doctor.Repair{What: "restart it", NeedsPrivilege: true, EndsTerminals: true, Remedy: doctor.RestartNode},
			},
		},
	})
	lines := []string{
		"sudo -n install -d -o distributed -g distributed " + dir,
		"sudo -n systemctl restart distributed-node",
		"sudo -n " + self(t) + " wait-system node",
	}
	for _, line := range lines {
		f.says(line, "")
	}

	got := fixed(t, f, nil, agreed())
	for _, check := range []string{"node.config.project-dir", "node.runtime.version"} {
		if o := outcome(t, got, check); o.Did != doctor.Applied {
			t.Errorf("%s was not repaired: %s %s", check, o.Did, o.Why)
		}
	}
	for _, line := range lines {
		if !f.ran(line) {
			t.Errorf("%q was not run; the machine was asked %v", line, f.asked)
		}
	}
}

// Naming checks restricts the run to those, and nothing else is touched.
func TestNamingChecksRestrictsTheRun(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "srv", "projects")
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": dir})
	f.env(setup.Node, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": "/elsewhere"})

	got := fixed(t, f, []string{"node.config.stray"}, agreed())

	for _, step := range got.Plan.Steps {
		t.Errorf("%v was in a run restricted to node.config.stray", step.Checks)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the project directory was made in a run that did not name it")
	}
}

// Plan order is the order repairs have to happen in, not the order findings
// were reported in; one repair answering several findings is one step; and
// what fix cannot do is left for the operator.
func TestThePlanIsInTheOrderRepairsHappen(t *testing.T) {
	repair := func(remedy doctor.Remedy) *doctor.Repair {
		return &doctor.Repair{
			What: string(remedy), Remedy: remedy,
			Apply: func(context.Context, doctor.Machine) error { return nil },
		}
	}
	report := doctor.Report{Results: []doctor.Result{
		{Check: "node.runtime.version", Component: doctor.Node, Status: doctor.Warn, Repair: repair(doctor.RestartNode)},
		{Check: "app.hub.scheme", Component: doctor.App, Status: doctor.Fail, Repair: &doctor.Repair{What: "retype it", Command: "Change it."}},
		{Check: "hubd.runtime.version", Component: doctor.Hubd, Status: doctor.Warn, Repair: repair(doctor.RestartHub)},
		{Check: "node.runtime.listener", Component: doctor.Node, Status: doctor.Fail, Repair: repair(doctor.RestartNode)},
		{Check: "node.config.project-dir", Component: doctor.Node, Status: doctor.Fail, Repair: repair(doctor.MakeProjectDir)},
		{Check: "node.runtime.connection", Component: doctor.Node, Status: doctor.Warn, Repair: repair(doctor.EnrollNode)},
		{Check: "hubd.runtime.reachable", Component: doctor.Hubd, Status: doctor.Warn, Repair: repair(doctor.StartHub)},
		{Check: "app.hub.address", Component: doctor.App, Status: doctor.Fail, Repair: &doctor.Repair{What: "retype it", Command: "Change it."}},
		{Check: "node.runtime.reachable", Component: doctor.Node, Status: doctor.Pass},
	}}

	plan := doctor.PlanFix(report, nil)
	var steps [][]string
	for _, step := range plan.Steps {
		steps = append(steps, step.Checks)
	}
	want := [][]string{
		{"node.config.project-dir"},
		{"hubd.runtime.reachable"},
		{"hubd.runtime.version"},
		{"node.runtime.connection"},
		{"node.runtime.version", "node.runtime.listener"},
	}
	if !slices.EqualFunc(steps, want, slices.Equal) {
		t.Errorf("the steps are %v, want %v", steps, want)
	}
	if len(plan.Left) != 1 || plan.Left[0].Check != "app.hub.scheme" {
		t.Errorf("left for the operator: %+v", plan.Left)
	}
}

// listenerMismatch is a running node bound somewhere its configuration does
// not name, which is the one finding whose repair is a restart.
func listenerMismatch() diag.Report {
	return diag.Report{
		Version: "7.2.0", StartedAt: time.Now(), Listener: "127.0.0.1:31000",
		Hub:        "wss://hub.example/enroll",
		Connection: hublink.Connection{Connected: true, Since: time.Now(), Attempts: 1},
	}
}

// The backup of a database the hub is still using.
//
// hubd runs its database in WAL mode, so committed rows sit in the -wal file
// beside it until a checkpoint. A copy of the main file taken while the hub is
// up is a few kilobytes with no tables in it — and a backup is taken exactly
// while the old hub is still running. So the database here is opened the way
// hubd opens its own, written to, and the connection is held open across the
// backup.
func TestABackupOfADatabaseTheHubIsUsingIsComplete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")

	// hubd's own DSN, so the journal mode is the shipped one and not the
	// driver's default.
	live, err := sql.Open("sqlite",
		"file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open the database as hubd does: %v", err)
	}
	t.Cleanup(func() { _ = live.Close() })

	for _, statement := range []string{
		"PRAGMA user_version = " + strconv.Itoa(store.SchemaVersion()),
		"PRAGMA application_id = " + strconv.Itoa(store.ApplicationID),
		"CREATE TABLE nodes (id TEXT PRIMARY KEY)",
		"INSERT INTO nodes VALUES ('nod_abc')",
	} {
		if _, err := live.ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	// The precondition the whole test rests on: the rows are in the log and
	// not the main file. Without this, a build that copies the main file
	// passes for the wrong reason.
	if _, err := os.Stat(path + "-wal"); err != nil {
		t.Fatalf("no write-ahead log beside the database, so this proves nothing: %v", err)
	}

	if _, err := doctor.BackupHubDatabase(t.Context(), path, "v7.2.0"); err != nil {
		t.Fatalf("the backup was not taken: %v", err)
	}

	backup, err := sql.Open("sqlite", "file:"+path+".before-7.2.0?mode=ro")
	if err != nil {
		t.Fatalf("open the backup: %v", err)
	}
	t.Cleanup(func() { _ = backup.Close() })

	var version int
	if err := backup.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read the backup's schema: %v", err)
	}
	if version != store.SchemaVersion() {
		t.Errorf("the backup is at schema %d, want %d — it is the empty main file", version, store.SchemaVersion())
	}

	var id string
	if err := backup.QueryRowContext(t.Context(), "SELECT id FROM nodes").Scan(&id); err != nil {
		t.Fatalf("the backup has no nodes table, so the log was not in it: %v", err)
	}
	if id != "nod_abc" {
		t.Errorf("the backup holds %q, want the row the hub wrote", id)
	}
}

// A daemon that is down is started, not restarted. The same finding also
// covers a daemon from before the socket existed, which is running — and a
// restart would end its terminals with no confirmation asked for.
func TestADaemonThatIsDownIsStartedNotRestarted(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.says("systemctl --user start distributed-node", "")

	got := result(t, f.check(), "node.runtime.reachable")
	if got.Repair == nil || got.Repair.EndsTerminals {
		t.Fatalf("starting a stopped daemon is described as ending terminals: %+v", got.Repair)
	}

	// Applied with a short patience: nothing here starts a daemon, so what is
	// asserted is the command that was issued and that the failure names the
	// socket, not that anything came back.
	options := agreed()
	options.Settle = 100 * time.Millisecond
	run := fixed(t, f, []string{"node.runtime.reachable"}, options)
	if !f.ran("systemctl --user start distributed-node") {
		t.Error("the daemon was not started")
	}
	if f.ran("systemctl --user restart distributed-node") {
		t.Error("the daemon was restarted, which ends the terminals of one that was running")
	}
	if o := outcome(t, run, "node.runtime.reachable"); o.Did != doctor.Failed ||
		!strings.Contains(o.Why, "has not answered") {
		t.Errorf("a daemon that never came back is not reported as such: %s %s", o.Did, o.Why)
	}
}

// schemaOf is a database file's user_version, read the way the doctor reads it.
func schemaOf(t *testing.T, path string) int {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var version int
	if err := db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read the schema of %s: %v", path, err)
	}

	return version
}

// Enrolling asks for what it needs: the hub's password when a hub runs on this
// machine, handed to `enroll` on its standard input and never in its
// arguments; the Nodes screen's line when the hub is elsewhere.
func TestEnrollingAsksForWhatItNeeds(t *testing.T) {
	const password = "correct-horse-battery-staple"

	for _, local := range []bool{true, false} {
		f := newFixture(t)
		node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
		serves(t, f, diag.Report{Version: "7.2.0", StartedAt: time.Now(), Listener: "127.0.0.1:29777"})
		enroll := filepath.Join(f.root, "usr", "bin", "distributed-node") + " enroll --service user"
		answer := password
		if local {
			hub(f, filepath.Join(f.root, "hub.db"))
		} else {
			if err := os.Remove(filepath.Join(f.root, "usr", "bin", "distributed-hubd")); err != nil {
				t.Fatal(err)
			}
			answer = "distributed-node enroll --hub wss://hub.example/enroll --enroll-token enr_abc"
			enroll += " --hub wss://hub.example/enroll --enroll-token enr_abc"
		}
		f.says(enroll, "")

		var asked ask.Question
		got := fixed(t, f, []string{"node.hub.enrolled"}, doctor.Options{
			Confirm: func(doctor.FixPlan) bool { return true },
			Answer: func(q ask.Question) (string, error) {
				asked = q

				return answer, nil
			},
		})
		if o := outcome(t, got, "node.hub.enrolled"); o.Did != doctor.Applied {
			t.Fatalf("local=%v: the node was not enrolled: %s %s", local, o.Did, o.Why)
		}
		// `enroll` restarts the node, so the plan has to say so.
		if steps := got.Plan.Steps; len(steps) != 1 || !steps[0].Repair.EndsTerminals {
			t.Errorf("local=%v: enrolling is not said to end running terminals: %+v", local, steps)
		}
		if !f.ran(enroll) {
			t.Errorf("local=%v: %q was not run; the machine was asked %v", local, enroll, f.asked)
		}

		if local {
			if asked.Kind != ask.Secret || f.stdin[enroll] != password+"\n" {
				t.Errorf("the password was asked as %s and handed over as %q", asked.Kind, f.stdin[enroll])
			}
			for _, line := range f.asked {
				if strings.Contains(line, password) {
					t.Errorf("the password is in a command line: %s", line)
				}
			}

			continue
		}
		if asked.Kind != ask.Value || asked.Validate("enroll --hub wss://hub.example/enroll") == nil {
			t.Errorf("a line with no token is accepted: %+v", asked)
		}
	}
}
