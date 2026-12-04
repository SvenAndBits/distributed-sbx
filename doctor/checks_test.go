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

// node is a node installed in one scope, with that scope turned on and the
// other one off — the ordinary machine the interesting tests vary from.
func node(f *fixture, scope setup.Scope, env map[string]string) {
	f.t.Helper()

	f.installs(setup.Node, "7.2.0")
	f.installs(setup.Hub, "7.2.0")

	for _, other := range []setup.Scope{setup.System, setup.User} {
		f.unit(setup.Node, other)
		f.turnedOn(setup.Node, other, other == scope)
		f.turnedOn(setup.Hub, other, false)
	}

	f.env(setup.Node, scope, env)
}

func TestTheScopeThatIsTurnedOnIsTheOneReported(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	got := result(t, f.check(), "node.service.scope")
	wantStatus(t, got, doctor.Pass)

	// The environment file named has to be the one the running unit reads.
	// Every check after this one reads it, so naming the other scope's file
	// would produce a whole diagnosis of a daemon that is not running.
	want := filepath.Join(f.home, ".config", "distributed", "node.env")
	if !strings.Contains(got.Observed, want) {
		t.Errorf("the scope check names %q, want it to name %s", got.Observed, want)
	}
}

func TestBothScopesTurnedOnIsAFailureAndNotAGuess(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.turnedOn(setup.Node, setup.System, true)

	report := f.check()

	got := result(t, report, "node.service.scope")
	wantStatus(t, got, doctor.Fail)

	if got.Repair == nil {
		t.Fatal("both scopes on proposes no repair")
	}
	if !got.Repair.EndsTerminals {
		t.Error("turning off one of two node units does not say it ends terminals, and it does")
	}

	// And nothing downstream may have picked one of the two files anyway.
	// Reading a configuration chosen by a guess is the exact failure the scope
	// detection exists to prevent, so the checks that would need one must be
	// absent rather than answered.
	for _, check := range []string{"node.config.project-dir", "node.hub.enrolled", "node.config.stray"} {
		if _, ok := report.Find(check); ok {
			t.Errorf("%s was answered on a machine where no scope is settled", check)
		}
	}
}

// With both scopes on, both environment files are read — by one daemon each.
// The stray finding would say nothing on this machine reads them, contradicting
// the scope finding printed directly above it, and would propose a repair with
// `--service` and nothing after it.
func TestTwoDaemonsMeansNeitherFileIsStray(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.env(setup.Node, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": "/srv/elsewhere"})
	f.turnedOn(setup.Node, setup.System, true)

	if got, ok := f.check().Find("node.config.stray"); ok {
		t.Errorf("both scopes on reports a stray file: %s", got.Observed)
	}
}

// With no scope on, the files really are read by nobody — but there is no
// active scope to name in the repair, and `--service` followed by nothing is
// not a line anybody can type.
func TestAStrayFileWithNoScopeTurnedOnStillProposesSomethingTypeable(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.env(setup.Node, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": "/srv/elsewhere"})
	f.turnedOn(setup.Node, setup.User, false)

	got := result(t, f.check(), "node.config.stray")
	if got.Repair == nil {
		t.Fatal("a stray file proposes no repair")
	}
	if strings.HasSuffix(got.Repair.Command, "--service ") || strings.Contains(got.Repair.Command, "--service  ") {
		t.Errorf("the repair names no scope after --service: %q", got.Repair.Command)
	}
}

// DISTRIBUTED_CREDENTIALS holds the path to the credential, not the credential.
// It contains the word, so a redaction rule matching by substring replaces it
// with "(set)" — and every check that then opens that path reports a node with
// a perfectly good credential as never having been claimed.
func TestTheCredentialPathIsAPathAndNotASecret(t *testing.T) {
	f := newFixture(t)

	where := filepath.Join(f.home, "elsewhere", "credentials.json")
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": f.home,
		"DISTRIBUTED_CREDENTIALS": where,
	})
	f.write(where, `{"version":1,"hub":"wss://hub.example/enroll","nodeId":"nod_abc","credential":"ndc_secret"}`)

	report := f.check()

	got := result(t, report, "node.hub.enrolled")
	wantStatus(t, got, doctor.Pass)
	if !strings.Contains(got.Observed, "nod_abc") {
		t.Errorf("the node's credential was not read from the path it names: %s", got.Observed)
	}

	if env := report.Installations[0].Service.Env; env["DISTRIBUTED_CREDENTIALS"] != where {
		t.Errorf("the credential path reads as %q, want the path %q", env["DISTRIBUTED_CREDENTIALS"], where)
	}

	// And the credential inside that file is still never printed.
	rendered, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal the report: %v", err)
	}
	if strings.Contains(string(rendered), "ndc_secret") {
		t.Errorf("the node credential is in the report:\n%s", rendered)
	}
}

// unreadableEnv puts a directory where a scope's environment file should be:
// setup.ReadEnv fails on it, which is the shape of a file this process may not
// read without the suite running as two users.
func unreadableEnv(t *testing.T, path string) {
	t.Helper()

	if err := os.Remove(path); err != nil {
		t.Fatalf("clear the environment file: %v", err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("make the environment file unreadable: %v", err)
	}
}

// An environment file that could not be read is not a file that sets nothing.
// It is one failure naming the file and the error, and nothing that would have
// read it — the project directory, the hub, the legacy settings a custom
// credential path could name — is answered about a file nobody opened.
func TestAnUnreadableEnvironmentFileIsNeverReportedAsEmpty(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	env := filepath.Join(f.home, ".config", "distributed", "node.env")
	unreadableEnv(t, env)

	report := f.check()
	got := result(t, report, "node.config.env")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, env) {
		t.Errorf("the failure does not name the file: %s", got.Observed)
	}
	for _, check := range []string{
		"node.config.project-dir", "node.hub.enrolled", "node.hub.agreement", "node.hub.scheme",
		"node.runtime.reachable",
	} {
		if found, ok := report.Find(check); ok {
			t.Errorf("%s answered about a file nobody read: %s", check, found.Observed)
		}
	}
}

// As root, a system daemon's file that cannot be read is a real failure with
// the real error, and nothing tells the operator to run anything differently.
func TestAsRootAnUnreadableSystemFileIsAFailure(t *testing.T) {
	f := newFixture(t)
	root := 0
	f.uid = &root
	node(f, setup.System, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	unreadableEnv(t, filepath.Join(f.root, "etc", "distributed", "node.env"))

	got := result(t, f.check(), "node.config.env")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "is a directory") || got.Repair != nil {
		t.Errorf("the failure does not carry the error, or proposes something: %+v", got)
	}
}

func TestUnitFilesInstalledAndNoneTurnedOn(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	f.turnedOn(setup.Node, setup.User, false)

	wantStatus(t, result(t, f.check(), "node.service.scope"), doctor.Warn)
}

func TestSettingsInAScopeNobodyReads(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	// The state this check exists for: a real environment file, for a real
	// unit, that the running daemon does not read. Editing it changes nothing,
	// and nothing else on the machine says so.
	stray := f.env(setup.Node, setup.System, map[string]string{
		"DISTRIBUTED_PROJECT_DIR":  "/srv/somewhere-else",
		"DISTRIBUTED_ENROLL_TOKEN": "enr_thisisasecret",
	})

	report := f.check()

	got := result(t, report, "node.config.stray")
	wantStatus(t, got, doctor.Warn)

	if !strings.Contains(strings.Join(got.Evidence, " "), stray) {
		t.Errorf("the stray finding does not name %s: %v", stray, got.Evidence)
	}

	// The active scope's setting is still the one reported, not the stray one.
	if dir := result(t, report, "node.config.project-dir"); !strings.Contains(dir.Observed, f.home) {
		t.Errorf("the project directory check read the stray file: %s", dir.Observed)
	}
}

// A report is pasted into issues and captured by scripts, and one of the
// settings in a node's environment file is an enrolment token. A token with
// uses left on it is enough to enrol a machine into somebody's fleet.
func TestNoSecretReachesTheReport(t *testing.T) {
	const token = "enr_thisisasecret"

	f := newFixture(t)
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR":  f.home,
		"DISTRIBUTED_ENROLL_TOKEN": token,
	})
	f.env(setup.Node, setup.System, map[string]string{"DISTRIBUTED_ENROLL_TOKEN": token})

	report := f.check()

	rendered, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal the report: %v", err)
	}
	if strings.Contains(string(rendered), token) {
		t.Errorf("the enrolment token is in the JSON report:\n%s", rendered)
	}

	var text strings.Builder
	if err := doctor.RenderCheck(&text, report, true); err != nil {
		t.Fatalf("render the report: %v", err)
	}
	if strings.Contains(text.String(), token) {
		t.Errorf("the enrolment token is in the rendered report:\n%s", text.String())
	}

	// The setting being present is still reported — that is the finding an
	// operator needs, and it is not the value.
	env := report.Installations[0].Service.Env
	if env["DISTRIBUTED_ENROLL_TOKEN"] != "(set)" {
		t.Errorf("the enrolment token reads as %q, want it reported as set", env["DISTRIBUTED_ENROLL_TOKEN"])
	}
}

func TestANodeWithNowhereToPutCheckoutsWillNotStart(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{})

	got := result(t, f.check(), "node.config.project-dir")
	wantStatus(t, got, doctor.Fail)

	if got.Repair == nil || !got.Repair.EndsTerminals {
		t.Error("setting the project directory restarts the daemon and does not say so")
	}
}

func TestAProjectDirectoryThatIsNotThere(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": filepath.Join(f.root, "no", "such", "place"),
	})

	wantStatus(t, result(t, f.check(), "node.config.project-dir"), doctor.Fail)
}

// credentials writes a node's credential file where the user-scope daemon keeps
// one when nothing names another path.
func credentials(f *fixture, hub string) {
	f.t.Helper()

	f.write(filepath.Join(f.home, ".distributed", "credentials.json"),
		`{"version":1,"hub":"`+hub+`","nodeId":"nod_abc","credential":"ndc_secret"}`)
}

func TestTheEnvironmentAndTheCredentialNamingDifferentHubs(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": f.home,
		"DISTRIBUTED_HUB":         "wss://new.example/enroll",
	})
	credentials(f, "wss://old.example/enroll")

	got := result(t, f.check(), "node.hub.agreement")
	wantStatus(t, got, doctor.Fail)

	for _, hub := range []string{"new.example", "old.example"} {
		if !strings.Contains(got.Observed, hub) {
			t.Errorf("the disagreement does not name %s: %s", hub, got.Observed)
		}
	}
}

func TestACredentialWithNoHubSettingIsTheOneUsed(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "wss://hub.example/enroll")

	wantStatus(t, result(t, f.check(), "node.hub.agreement"), doctor.Pass)
}

func TestANodeDiallingAnotherMachineWithoutTLS(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "ws://hub.example/enroll")

	got := result(t, f.check(), "node.hub.scheme")
	wantStatus(t, got, doctor.Fail)

	if !strings.Contains(got.Observed, "clear") {
		t.Errorf("the finding does not say the credential is in the clear: %s", got.Observed)
	}
}

func TestAHubOnThisMachineOverLoopbackNeedsNoTLS(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})
	credentials(f, "ws://127.0.0.1:3100/enroll")

	wantStatus(t, result(t, f.check(), "node.hub.scheme"), doctor.Pass)
}

func TestANodeThatHasNeverBeenClaimed(t *testing.T) {
	f := newFixture(t)
	node(f, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	got := result(t, f.check(), "node.hub.enrolled")
	wantStatus(t, got, doctor.Warn)

	if got.Repair == nil || !strings.Contains(got.Repair.What, "enroll") || got.Repair.Command != "" {
		t.Errorf("an unclaimed node is not told to enrol, or is given a line with a hole in it: %+v", got.Repair)
	}
}
