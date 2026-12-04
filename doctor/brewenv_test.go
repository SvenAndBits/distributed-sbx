package doctor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// A Homebrew daemon installed before the env file carried its settings in the
// plist `brew services` loads. The update copies them into the file the new
// service reads before brew moves it, because the restart regenerates that
// plist without them.

// brewNode is a node Homebrew installed at 7.1.0, running as a service whose
// loaded plist is the recorded one in testdata, with 7.2.0 on offer.
func brewNode(t *testing.T, f *fixture) string {
	t.Helper()

	f.machineGOOS, f.machineArch = "darwin", "arm64"
	path := filepath.Join(f.root, "opt", "homebrew", "Cellar", "distributed-node", "7.1.0", "bin", "distributed-node")
	f.write(path, "#!/bin/sh\n")
	f.onPath = map[string]string{"distributed-node": path}
	f.says(path+" --version", "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_darwin_arm64.tar.gz")
	f.says("brew trust svenandbits/distributed-sbx", "")
	f.says("brew upgrade distributed-node", "")
	f.says("brew services info distributed-node --json", `[{"name":"distributed-node","running":true}]`)
	f.says("brew services restart distributed-node", "")

	recorded, err := os.ReadFile(filepath.Join("testdata", "homebrew.mxcl.distributed-node.plist"))
	if err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(f.home, "Library", "LaunchAgents", "homebrew.mxcl.distributed-node.plist")
	f.write(plist, string(recorded))

	return plist
}

func nodeEnv(t *testing.T, f *fixture) map[string]string {
	t.Helper()

	env, err := setup.ReadEnv(filepath.Join(f.home, ".config", "distributed", "node.env"))
	if err != nil {
		t.Fatal(err)
	}

	return env
}

func nodeStep(t *testing.T, f *fixture) doctor.Step {
	t.Helper()

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	target, err := doctor.ResolveRelease(t.Context(), f.machine(), "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	for _, step := range doctor.PlanUpdate(f.machine(), installations, target, nil).Steps {
		if step.Component == doctor.Node {
			return step
		}
	}
	t.Fatal("the plan has no node step")

	return doctor.Step{}
}

// The plist's DISTRIBUTED_* settings land in node.env before brew is asked to
// do anything, a setting the file already makes keeps the file's value, and
// what the formula set for launchd's own sake stays behind.
func TestABrewNodesSettingsAreCarriedIntoItsEnvFileBeforeItMoves(t *testing.T) {
	f := newFixture(t)
	brewNode(t, f)
	f.write(filepath.Join(f.home, ".config", "distributed", "node.env"),
		"DISTRIBUTED_PROJECT_DIR=/Users/operator/elsewhere\n")

	if step := nodeStep(t, f); !strings.Contains(step.Cost,
		"homebrew.env-file copies DISTRIBUTED_ADDR, DISTRIBUTED_HUB, DISTRIBUTED_NAME") {
		t.Errorf("the plan does not preview the copy: %s", step.Cost)
	}

	f.effect("brew upgrade distributed-node", func() {
		if nodeEnv(t, f)["DISTRIBUTED_HUB"] == "" {
			t.Error("brew moved the node before its settings were carried")
		}
	})

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if why := saidOf(t, u, doctor.Node); !strings.Contains(why, "homebrew.env-file: copied") {
		t.Errorf("the move does not say what it carried: %s", why)
	}

	want := map[string]string{
		"DISTRIBUTED_ADDR":        "127.0.0.1:29777",
		"DISTRIBUTED_HUB":         "wss://hub.example/enroll",
		"DISTRIBUTED_NAME":        "Q&A box",
		"DISTRIBUTED_PROJECT_DIR": "/Users/operator/elsewhere",
	}
	env := nodeEnv(t, f)
	if len(env) != len(want) {
		t.Errorf("node.env holds %v, want %v", env, want)
	}
	for name, value := range want {
		if env[name] != value {
			t.Errorf("%s = %q, want %q", name, env[name], value)
		}
	}

	// Rerun, there is nothing left to carry.
	if step := nodeStep(t, f); strings.Contains(step.Cost, "homebrew.env-file") {
		t.Errorf("a second plan would carry again: %s", step.Cost)
	}
}

// A plist that cannot be read stops the node's move before brew touches it:
// moving it would regenerate the plist and lose what it could not read.
func TestABrewNodeWhosePlistCannotBeReadIsNotMoved(t *testing.T) {
	f := newFixture(t)
	plist := brewNode(t, f)
	f.write(plist, "<plist><dict>")

	if step := nodeStep(t, f); !strings.Contains(step.Cost, "cannot run") {
		t.Errorf("the plan does not say the copy will fail: %s", step.Cost)
	}

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := done(t, u, doctor.Node); d.Did != doctor.Failed || !strings.Contains(d.Why, plist) {
		t.Errorf("the move did not stop naming the plist: %s %s", d.Did, d.Why)
	}
	if f.ran("brew upgrade distributed-node") {
		t.Error("brew moved a node whose settings could not be carried")
	}
}

// A service never started has no plist, and nothing to carry.
func TestABrewNodeWithNoLoadedServiceCarriesNothing(t *testing.T) {
	f := newFixture(t)
	plist := brewNode(t, f)
	if err := os.Remove(plist); err != nil {
		t.Fatal(err)
	}

	if step := nodeStep(t, f); strings.Contains(step.Cost, "homebrew.env-file") {
		t.Errorf("the plan would carry from a plist that is not there: %s", step.Cost)
	}
}

// A hub whose plist named its database carries that into hubd.env first, and
// the backup ahead of the move is of that database rather than the default.
func TestABrewHubsCarriedDatabaseIsTheOneBackedUp(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS = "darwin"
	path := filepath.Join(f.root, "opt", "homebrew", "Cellar", "distributed-hubd", "7.1.0", "bin", "distributed-hubd")
	f.write(path, "#!/bin/sh\n")
	f.onPath = map[string]string{"distributed-hubd": path}
	f.says(path+" --version", "7.1.0")
	db := filepath.Join(f.root, "srv", "hub.db")
	f.write(db, "")
	database(t, db, store.SchemaVersion())
	f.write(filepath.Join(f.home, "Library", "LaunchAgents", "homebrew.mxcl.distributed-hubd.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>EnvironmentVariables</key>
	<dict>
		<key>DISTRIBUTED_DB</key>
		<string>`+db+`</string>
	</dict>
</dict>
</plist>
`)
	release(t, f, "7.2.0", "distributed-hubd_7.2.0_darwin_amd64.tar.gz")
	f.says("brew trust svenandbits/distributed-sbx", "")
	f.says("brew upgrade distributed-hubd", "")
	f.says("brew services info distributed-hubd --json", `[{"name":"distributed-hubd","running":true}]`)
	f.says("brew services restart distributed-hubd", "")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if why := saidOf(t, u, doctor.Hubd); !strings.Contains(why, "backed up to "+db+".before-7.2.0") {
		t.Errorf("the carried database was not the one backed up: %s", why)
	}
}

// A node moved by a plain `brew upgrade` has not restarted yet, and its plist
// still holds the settings: `check` says so while it does, `fix` carries them,
// and then the finding is gone.
func TestCheckFindsSettingsOnlyThePlistHoldsAndFixCarriesThem(t *testing.T) {
	f := newFixture(t)
	brewNode(t, f)

	result, found := f.check().Find("node.homebrew.env-file")
	if !found || result.Status != doctor.Fail || !strings.Contains(result.Observed, "DISTRIBUTED_HUB") {
		t.Fatalf("check found %+v, want a failure naming the settings", result)
	}

	got := fixed(t, f, []string{"node.homebrew.env-file"}, agreed())
	if _, found := got.After.Find("node.homebrew.env-file"); found {
		t.Error("the finding is still there after fix")
	}
	if nodeEnv(t, f)["DISTRIBUTED_PROJECT_DIR"] != "/Users/operator/projects" {
		t.Errorf("node.env holds %v, want the plist's settings", nodeEnv(t, f))
	}
}

// A service started under sudo is a LaunchDaemon, which reads no env file this
// writes. It is named, and the node is not moved.
func TestABrewNodeRunAsALaunchDaemonIsNamedAndNotMoved(t *testing.T) {
	f := newFixture(t)
	brewNode(t, f)
	system := filepath.Join(f.root, "Library", "LaunchDaemons", "homebrew.mxcl.distributed-node.plist")
	f.write(system, "")

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := done(t, u, doctor.Node); d.Did != doctor.Failed || !strings.Contains(d.Why, system) {
		t.Errorf("the move did not stop naming the LaunchDaemon: %s %s", d.Did, d.Why)
	}
	if f.ran("brew upgrade distributed-node") {
		t.Error("brew moved a node run as a LaunchDaemon")
	}
}

// A dictionary that is not key and string pairs is refused, naming the element
// that is out of place rather than reading a value as a name.
func TestAPlistWhoseEnvironmentIsNotPairsIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ dict, want string }{
		"odd":        {"<key>DISTRIBUTED_HUB</key>", "1 elements"},
		"not a key":  {"<string>a</string><string>b</string>", "<string> where a <key>"},
		"not string": {"<key>DISTRIBUTED_HUB</key><integer>1</integer>", "DISTRIBUTED_HUB a <integer>"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			plist := brewNode(t, f)
			f.write(plist, "<plist><dict><key>EnvironmentVariables</key><dict>"+tc.dict+"</dict></dict></plist>")

			result, found := f.check().Find("node.homebrew.env-file")
			if !found || !strings.Contains(result.Observed, tc.want) {
				t.Errorf("check found %+v, want %q named", result, tc.want)
			}
		})
	}
}

// saidOf is everything an update reported of one component, as one line; a
// step of it that did not apply fails the test.
func saidOf(t *testing.T, u doctor.Updated, component doctor.Component) string {
	t.Helper()

	var said []string
	for _, d := range doneTo(u, component) {
		if d.Did != doctor.Applied {
			t.Errorf("%s: %s %s", component, d.Did, d.Why)
		}
		said = append(said, d.Why)
	}

	return strings.Join(said, "; ")
}
