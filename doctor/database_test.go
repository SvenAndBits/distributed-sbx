package doctor_test

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // the driver, registered as "sqlite"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// hub is a hub installed in one scope with that scope turned on, keeping its
// database at the path given.
func hub(f *fixture, db string) {
	f.t.Helper()

	f.installs(setup.Hub, "7.2.0")

	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.unit(setup.Hub, scope)
		f.turnedOn(setup.Hub, scope, scope == setup.User)
	}

	f.env(setup.Hub, setup.User, map[string]string{
		"DISTRIBUTED_DB":         db,
		"DISTRIBUTED_ORIGINS":    "https://app.example",
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
		"DISTRIBUTED_ADDR":       hello(f.t, "7.2.0"),
	})
}

// database makes a real SQLite file at the given schema version, marked as
// hubd's migrations mark it once the baseline is applied. At version 0 it is
// the empty file hubd accepts as new.
//
// A real one, written by the same driver hubd uses, because the thing under
// test is reading a number out of a database and a stand-in for a database
// would be a stand-in for the thing under test. It is also the only way to be
// sure the read works at all: the number lives in the file header, and a fake
// that put it somewhere else would prove nothing.
func database(t *testing.T, path string, version int) {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("make a database at %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.ExecContext(t.Context(), fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		t.Fatalf("set the schema version: %v", err)
	}
	if version == 0 {
		return
	}
	if _, err := db.ExecContext(t.Context(), fmt.Sprintf("PRAGMA application_id = %d", store.ApplicationID)); err != nil {
		t.Fatalf("set the application id: %v", err)
	}
}

// A database hubd's migrations did not create is refused by hubd at startup:
// the doctor says it needs a fresh database instead of calling it newer or
// announcing a migration hubd will not run.
func TestADatabaseHubdDidNotCreateNeedsAFreshDatabase(t *testing.T) {
	for name, statements := range map[string]string{
		"a version without the application id": "PRAGMA user_version = 140",
		"tables without a version":             "CREATE TABLE sessions (id TEXT PRIMARY KEY)",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.root, "hub.db")
			hub(f, path)
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), statements); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			got := result(t, f.check(), "hubd.database.schema")
			wantStatus(t, got, doctor.Fail)
			if !strings.Contains(got.Observed, "not created by distributed-sbx hubd") || !strings.Contains(got.Observed, "fresh database") {
				t.Errorf("observed = %q, want it to say hubd did not create it and a fresh database is needed", got.Observed)
			}
		})
	}
}

func TestADatabaseAtTheSchemaThisHubKnows(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	database(t, path, store.SchemaVersion())

	wantStatus(t, result(t, f.check(), "hubd.database.schema"), doctor.Pass)
}

// The upgrade about to happen, said before it happens. Migrations have no down
// path, so the sentence is only useful in front of the start that applies them.
func TestADatabaseBehindThisHubWillBeMigrated(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	database(t, path, store.SchemaVersion()-1)

	got := result(t, f.check(), "hubd.database.schema")
	wantStatus(t, got, doctor.Warn)

	// The advice is the doctor's own repair, not `cp`: hubd keeps this
	// database in WAL mode, and a file copy taken while the hub is up has no
	// tables in it — which is the very thing this repair exists to avoid.
	if got.Repair == nil || got.Repair.Apply == nil || got.Repair.Fix != "backs it up" {
		t.Errorf("a pending migration is not backed up by fix: %+v", got.Repair)
	}
	if got.Repair != nil && strings.Contains(got.Repair.Command, "cp ") {
		t.Errorf("the advice is a file copy, which is empty on a live WAL database: %s", got.Repair.Command)
	}
}

// hubd refuses a database from a newer hubd rather than opening it, so this is
// a daemon that will not start. Said here it is a sentence before the fact.
func TestADatabaseFromANewerHub(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	database(t, path, store.SchemaVersion()+1)

	wantStatus(t, result(t, f.check(), "hubd.database.schema"), doctor.Fail)
}

// A hub installed and never started has no database, and that is not a fault.
func TestNoDatabaseYet(t *testing.T) {
	f := newFixture(t)
	hub(f, filepath.Join(f.root, "not-yet.db"))

	wantStatus(t, result(t, f.check(), "hubd.database.schema"), doctor.Pass)
}

func TestAFileThatIsNotADatabase(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	f.write(path, "this is not a database\n")

	wantStatus(t, result(t, f.check(), "hubd.database.schema"), doctor.Fail)
}

// The relay setting is checked the way hubd checks it at startup: one it
// refuses is a hub that does not start. No relay is a choice, not a finding.
func TestTheRelaySettingIsTheOneHubdAccepts(t *testing.T) {
	for name, tc := range map[string]struct {
		host string
		want doctor.Status
		none bool
	}{
		"off":                         {host: "", none: true},
		"outside the hub's namespace": {host: "relay.example", want: doctor.Pass},
		"the hub inside it":           {host: "example", want: doctor.Fail},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.root, "hub.db")
			hub(f, path)
			env := filepath.Join(f.home, ".config", "distributed", "hubd.env")
			if err := setup.MergeEnv(env, map[string]string{"DISTRIBUTED_RELAY_HOST": tc.host}); err != nil {
				t.Fatal(err)
			}

			report := f.check()
			got, found := report.Find("hubd.config.relay")
			if tc.none {
				if found {
					t.Errorf("no relay is reported: %s", got.Observed)
				}

				return
			}
			if !found {
				t.Fatal("the relay setting was not checked")
			}
			wantStatus(t, got, tc.want)
		})
	}
}

// The running hub is asked which version it is, and one still running an older
// binary than the one installed says so.
func TestAHubStillRunningAnOlderBinary(t *testing.T) {
	f := newFixture(t)
	hub(f, filepath.Join(f.root, "hub.db"))
	env := filepath.Join(f.home, ".config", "distributed", "hubd.env")
	address := hello(t, "7.1.0")
	if err := setup.MergeEnv(env, map[string]string{"DISTRIBUTED_ADDR": address}); err != nil {
		t.Fatal(err)
	}

	report := f.check()
	got := result(t, report, "hubd.runtime.version")
	wantStatus(t, got, doctor.Warn)
	if !strings.Contains(got.Observed, "7.2.0") || !strings.Contains(got.Observed, "7.1.0") {
		t.Errorf("the finding does not name both versions: %s", got.Observed)
	}
	if hubd := installation(t, f, doctor.Hubd); hubd.Runtime != nil {
		t.Errorf("discovery alone asked the hub: %+v", hubd.Runtime)
	}
	for _, found := range report.Installations {
		if found.Component == doctor.Hubd &&
			(found.Runtime == nil || found.Runtime.Version != "7.1.0" || found.Runtime.Address != address) {
			t.Errorf("the report does not carry what the hub said: %+v", found.Runtime)
		}
	}
}

// A hub that does not answer where its configuration says is not running, and
// fix starts it.
func TestAHubThatIsNotAnswering(t *testing.T) {
	f := newFixture(t)
	hub(f, filepath.Join(f.root, "hub.db"))
	env := filepath.Join(f.home, ".config", "distributed", "hubd.env")
	if err := setup.MergeEnv(env, map[string]string{"DISTRIBUTED_ADDR": notAHub(t)}); err != nil {
		t.Fatal(err)
	}

	got := result(t, f.check(), "hubd.runtime.reachable")
	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Apply == nil || got.Repair.Fix != "starts it" {
		t.Errorf("a stopped hub is not something fix starts: %+v", got.Repair)
	}
}

// hubIn is a hub turned on in one scope with nothing named in its environment
// file, which is the state the default resolution is about.
func hubIn(f *fixture, scope setup.Scope) {
	f.t.Helper()

	f.installs(setup.Hub, "7.2.0")

	for _, other := range []setup.Scope{setup.System, setup.User} {
		f.unit(setup.Hub, other)
		f.turnedOn(setup.Hub, other, other == scope)
	}

	f.env(setup.Hub, scope, map[string]string{
		"DISTRIBUTED_ORIGINS":    "https://app.example",
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
		"DISTRIBUTED_ADDR":       hello(f.t, "7.2.0"),
	})
}

// hubd has no system-scope database default on purpose: falling back to a home
// directory there names root's, and the daemon refuses to serve with nothing
// set. A doctor that filled in a plausible path would report "no database yet,
// hubd makes one at its first start" about a daemon that never starts.
func TestASystemHubThatNamesNoDatabase(t *testing.T) {
	f := newFixture(t)
	root := 0
	f.uid = &root
	hubIn(f, setup.System)

	got := result(t, f.check(), "hubd.database.schema")
	wantStatus(t, got, doctor.Fail)

	if !strings.Contains(got.Observed, "DISTRIBUTED_DB") {
		t.Errorf("the finding does not name the setting that is missing: %s", got.Observed)
	}
	if got.Repair == nil || !strings.Contains(got.Repair.What, "--db") {
		t.Error("a hub with no database is not told to name one")
	}
}

// The user scope does have one, and it is the daemon's own rather than a guess:
// that hub runs as the person typing this and resolves the same path from the
// same home.
func TestAUserHubUsesTheDaemonsOwnDefault(t *testing.T) {
	f := newFixture(t)
	hubIn(f, setup.User)

	got := result(t, f.check(), "hubd.database.schema")
	wantStatus(t, got, doctor.Pass)

	want := filepath.Join(f.home, ".distributed", "hub.db")
	if !strings.Contains(got.Observed, want) {
		t.Errorf("the user hub's database reads as %q, want it under %s", got.Observed, want)
	}
}

// The repair for a database from a newer hub has to be a line somebody can run,
// through whatever owns the installed hubd — not a verb this binary lacks.
func TestPuttingANewerHubBackGoesThroughItsOwner(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "hub.db")
	hub(f, path)
	database(t, path, store.SchemaVersion()+1)

	got := result(t, f.check(), "hubd.database.schema")
	if got.Repair == nil {
		t.Fatal("a newer database proposes no repair")
	}
	if strings.Contains(got.Repair.Command, "distributed-doctor") {
		t.Errorf("the repair names a verb this binary does not have: %q", got.Repair.Command)
	}
}

// The hubd side of the unreadable-environment-file rule. Its own test rather
// than a case in the node's, because the two took different routes to the same
// mistake: with the file unread a user-scope hub falls through to the daemon's
// own default database path and reports "there is no database yet" — a pass,
// about a state nobody looked at.
func TestAnUnreadableHubEnvironmentFileIsNeverReportedAsEmpty(t *testing.T) {
	f := newFixture(t)
	hubIn(f, setup.User)
	unreadableEnv(t, filepath.Join(f.home, ".config", "distributed", "hubd.env"))

	report := f.check()
	wantStatus(t, result(t, report, "hubd.config.env"), doctor.Fail)
	for _, check := range []string{"hubd.database.schema", "hubd.config.relay", "hubd.runtime.reachable"} {
		if got, ok := report.Find(check); ok {
			t.Errorf("%s answered about a file nobody read: %s", check, got.Observed)
		}
	}
}

// A repair has to be a line that works in the scope it is proposed for. The
// system project directory is made by root and given to the daemon's own user;
// the user one is the operator's own, and on a machine that has only ever run
// the user unit there is no `distributed` user for that line to name.
func TestTheRepairForAMissingProjectDirectoryFollowsTheScope(t *testing.T) {
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		t.Run(string(scope), func(t *testing.T) {
			f := newFixture(t)
			root := 0
			f.uid = &root
			node(f, scope, map[string]string{
				"DISTRIBUTED_PROJECT_DIR": filepath.Join(f.root, "no", "such", "place"),
			})

			got := result(t, f.check(), "node.config.project-dir")
			if got.Repair == nil {
				t.Fatal("a missing project directory proposes no repair")
			}

			names := strings.Contains(got.Repair.Command, "-o distributed")
			if scope == setup.System && !names {
				t.Errorf("the system repair does not give the directory to the daemon's user: %q",
					got.Repair.Command)
			}
			if scope == setup.User && names {
				t.Errorf("the user repair names a user that need not exist: %q", got.Repair.Command)
			}

			if sudo := strings.HasPrefix(got.Repair.Command, "sudo "); sudo != got.Repair.NeedsPrivilege {
				t.Errorf("the command says sudo=%v and the repair says needs-privilege=%v: %q",
					sudo, got.Repair.NeedsPrivilege, got.Repair.Command)
			}
		})
	}
}

// With both scopes on, both files are read — by one daemon each — so neither is
// a file nothing reads. The check standing down is not enough on its own: the
// field it reads is in `check --json` too, and would carry the same false
// claim to anything parsing that.
func TestTwoDaemonsMeansNeitherFileIsRecordedAsStray(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.env(setup.Node, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": "/srv/elsewhere"})
	f.turnedOn(setup.Node, setup.System, true)

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}

	// The node has to have been found at all, or the loop below asserts nothing
	// and the test passes for having looked at no machine.
	var node *doctor.Installation
	for i := range installations {
		if installations[i].Component == doctor.Node {
			node = &installations[i]
		}
	}
	if node == nil || node.Service == nil {
		t.Fatal("the node was not discovered, so there is nothing to assert about")
	}

	if stray := node.Service.Elsewhere; len(stray) > 0 {
		t.Errorf("both scopes on records %d file(s) as read by nobody: %+v", len(stray), stray)
	}
}

// The doctor is the third file that has to know where the system daemon lives,
// and nothing but a test can hold three files to one path. The node's own suite
// has the same test against the same script, for the same reason.
func TestTheSystemDaemonsHomeAgreesWithThePackage(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "packaging", "scripts", "node-postinstall.sh"))
	if err != nil {
		t.Fatalf("read the postinstall script: %v", err)
	}

	for _, want := range []string{
		"--home-dir " + doctor.SystemDaemonHome,
		"useradd --system",
	} {
		if !strings.Contains(string(script), want) {
			t.Errorf("the package does not contain %q, which the doctor assumes:\n%s", want, script)
		}
	}

	// And the user that home belongs to, anchored on the script's own line
	// rather than on the word: "distributed" appears a dozen times in there —
	// in `distributed-node`, in the home path, in the unit's description — so a
	// bare Contains would stay green through exactly the rename it exists to
	// catch. This line holds both constants and makeProjectDir's system command
	// to the package at once.
	// Anchored on the flag pair rather than on the mode as well, because the
	// doctor's line and the package's are not the same command: the package
	// makes the daemon's home at 0750, the doctor's repair makes a project
	// directory inside it. What has to agree is who ends up owning it.
	want := fmt.Sprintf("install -d -o %s -g %s", doctor.SystemDaemonUser, doctor.SystemDaemonUser)
	if !strings.Contains(string(script), want) {
		t.Errorf("the package does not contain %q, so the doctor gives directories to a user it does not make:\n%s",
			want, script)
	}
}
