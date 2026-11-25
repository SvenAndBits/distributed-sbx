package doctor_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/doctor"
	"github.com/SvenAndBits/distributed-sbx/setup"
)

// Planning an update, against a release recorded from gh.
//
// The release is what gh answered for a real one, shortened to the assets these
// tests name. It is recorded rather than fetched because the thing under test is
// the plan, and a plan asked for on a machine with no network or no login would
// be a plan that failed for a reason nobody asked about.

// release is a recorded release with the assets named, at the version given.
func release(t *testing.T, f *fixture, version string, assets ...string) {
	t.Helper()

	type asset struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	answer := struct {
		TagName string  `json:"tagName"`
		Assets  []asset `json:"assets"`
	}{TagName: "v" + version}
	for i, name := range assets {
		answer.Assets = append(answer.Assets, asset{Name: name, Size: int64(1000 + i)})
	}

	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("record the release: %v", err)
	}
	f.says("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets", string(raw))
}

// planFor plans against the fixture's machine and the recorded release.
func planFor(t *testing.T, f *fixture) doctor.Plan {
	t.Helper()

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	target, err := doctor.ResolveRelease(t.Context(), f.machine(), "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	return doctor.PlanUpdate(f.machine(), installations, target, nil)
}

// step is one component's row, failing the test when it is absent.
func step(t *testing.T, plan doctor.Plan, component doctor.Component) doctor.Step {
	t.Helper()

	for _, s := range plan.Steps {
		if s.Component == component {
			return s
		}
	}

	t.Fatalf("%s is not in the plan: %+v", component, plan.Steps)

	return doctor.Step{}
}

// debNode is a .deb-owned node at a version, with the hub absent and no scope
// on, which is enough machine to plan for.
func debNode(f *fixture, version string) {
	path := f.installs(setup.Node, version)
	f.says("dpkg -S "+path, "distributed-node: "+path)
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}
}

func TestADebIsMovedThroughApt(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb", "distributed-node_7.2.0_arm64.deb")

	plan := planFor(t, f)
	got := step(t, plan, doctor.Node)

	if !got.Changes {
		t.Fatalf("an older deb plans no change: %s", got.Action)
	}
	// The asset for this machine's architecture and no other, named the way
	// the release names it, and moved through the owner rather than around it.
	if got.Asset != "distributed-node_7.2.0_amd64.deb" {
		t.Errorf("the plan picked %q", got.Asset)
	}
	if !strings.HasPrefix(got.Action, "sudo apt install ./") {
		t.Errorf("a deb is not moved through apt: %s", got.Action)
	}
	if got.Size == 0 {
		t.Error("the plan carries no size for the download")
	}

	// Nothing runs this node, so nothing is restarted and nothing it costs.
	if got.Restarts != "" || got.Cost != "" {
		t.Errorf("a node nothing runs is planned a restart: %+v", got)
	}
}

// What a restart costs is said before it is done.
func TestARestartSaysWhatItCosts(t *testing.T) {
	f := newFixture(t)
	userNode(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	got := step(t, planFor(t, f), doctor.Node)
	if got.Restarts != "user service" || got.Cost != "ends running terminals" {
		t.Errorf("a user-service node's restart is planned as %q, costing %q", got.Restarts, got.Cost)
	}
}

// A pre-release's .deb is served as `7.3.0.alpha.0`: nfpm writes a `~` the
// release page does not allow.
func TestAPreReleaseDebIsNamedTheWayThePageServesIt(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.2.0")
	f.says("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets v7.3.0-alpha.0",
		`{"tagName":"v7.3.0-alpha.0","assets":[{"name":"distributed-node_7.3.0.alpha.0_amd64.deb","size":1}]}`)

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatal(err)
	}
	target, err := doctor.ResolveRelease(t.Context(), f.machine(), "v7.3.0-alpha.0")
	if err != nil {
		t.Fatal(err)
	}

	got := step(t, doctor.PlanUpdate(f.machine(), installations, target, nil), doctor.Node)
	if !got.Changes || got.Asset != "distributed-node_7.3.0.alpha.0_amd64.deb" {
		t.Errorf("the pre-release's .deb was not found: %+v", got)
	}
}

func TestACurrentMachinePlansNothing(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.2.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	plan := planFor(t, f)
	if plan.Changes() {
		t.Errorf("a machine already at the release plans changes: %+v", plan.Steps)
	}
	if got := step(t, plan, doctor.Node); !got.Current {
		t.Errorf("a current component does not say so: %+v", got)
	}
}

// A plan that moved a component backwards would move a hub's database
// backwards too, and that has no path.
func TestANewerInstallIsNotPlannedBackwards(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.3.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	got := step(t, planFor(t, f), doctor.Node)
	if got.Changes || !strings.Contains(got.Action, "downgrade") {
		t.Errorf("a newer install was planned backwards: %s", got.Action)
	}
}

func TestACheckoutBuildIsNotCompared(t *testing.T) {
	f := newFixture(t)
	debNode(f, "dev")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	got := step(t, planFor(t, f), doctor.Node)
	if got.Changes || !strings.Contains(got.Action, "checkout") {
		t.Errorf("a dev build was planned against a release: %s", got.Action)
	}
}

// v7.2.0 shipped before the doctor did, so it has no doctor package. That is
// a fact about the release and not a failure of the plan.
func TestAReleaseWithoutAPackageForAComponent(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.1.0")
	path := f.root + "/usr/bin/distributed-doctor"
	f.write(path, "#!/bin/sh\n")
	f.says(path+" --version", "7.1.0")
	f.says("dpkg -S "+path, "distributed-doctor: "+path)
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	plan := planFor(t, f)
	got := step(t, plan, doctor.Doctor)
	if got.Changes || got.Current || !strings.Contains(got.Action, "has no .deb package for doctor") {
		t.Errorf("a missing package is not reported as one: %s", got.Action)
	}

	// The node's step is unaffected by the doctor having nowhere to go.
	if !step(t, plan, doctor.Node).Changes {
		t.Error("the node was not planned because the doctor could not be")
	}
}

// The doctor moves first: it carries out the plan, and a release may need
// newer update logic than the doctor that made it.
func TestTheDoctorIsFirstInThePlan(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.1.0")
	path := f.root + "/usr/bin/distributed-doctor"
	f.write(path, "#!/bin/sh\n")
	f.says(path+" --version", "7.1.0")
	f.says("dpkg -S "+path, "distributed-doctor: "+path)
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb", "distributed-doctor_7.2.0_amd64.deb")

	plan := planFor(t, f)
	if len(plan.Steps) < 2 || plan.Steps[0].Component != doctor.Doctor {
		t.Errorf("the doctor is not first: %+v", plan.Steps)
	}
}

// A file nothing owns is reported and left: the plan names the tarball and
// says whose job it is.
func TestAnUnmanagedBinaryIsLeftToTheOperator(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Node, "7.1.0")
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.turnedOn(setup.Node, scope, false)
		f.turnedOn(setup.Hub, scope, false)
	}
	release(t, f, "7.2.0", "distributed-node_7.2.0_linux_amd64.tar.gz")

	got := step(t, planFor(t, f), doctor.Node)
	if got.Changes {
		t.Errorf("an unmanaged binary was planned to be written over: %s", got.Action)
	}
	if !strings.Contains(got.Action, "manual update") || got.Asset != "distributed-node_7.2.0_linux_amd64.tar.gz" {
		t.Errorf("the operator is not told which tarball, or that it is theirs to do: %s", got.Action)
	}
}

// The hub's other nodes are named as left alone, so "current" is never read
// as the fleet being current.
func TestAPlanNamesTheNodesItLeavesAlone(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatal(err)
	}
	target, err := doctor.ResolveRelease(t.Context(), f.machine(), "")
	if err != nil {
		t.Fatal(err)
	}
	if plan := doctor.PlanUpdate(f.machine(), installations, target, nil); len(plan.LeftAlone) != 0 {
		t.Errorf("a plan with no hub asked names something left alone: %+v", plan.LeftAlone)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/hub/hello", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	mux.HandleFunc("POST /api/auth/password", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"token":"tok"}`))
	})
	mux.HandleFunc("GET /api/nodes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"nod_b","version":"7.1.0","connected":false},{"id":"nod_a","version":"7.2.0","connected":true}]`))
	})
	mux.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)

	plan := doctor.PlanUpdateWithHub(t.Context(), f.machine(), installations, target, doctor.Hub{URL: hub.URL, Password: "x"})
	want := []doctor.Aside{{Name: "node nod_a", Why: "connected, at 7.2.0"}, {Name: "node nod_b", Why: "not connected, at 7.1.0"}}
	if !slices.Equal(plan.LeftAlone, want) {
		t.Errorf("left alone: %+v, want %+v", plan.LeftAlone, want)
	}
}

// A named release goes to gh by name; nothing is resolved from "latest" when
// the operator said which.
func TestANamedReleaseIsTheOneAskedFor(t *testing.T) {
	f := newFixture(t)
	f.says("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets v7.3.0-alpha.0",
		`{"tagName":"v7.3.0-alpha.0","assets":[]}`)

	got, err := doctor.ResolveRelease(t.Context(), f.machine(), "v7.3.0-alpha.0")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.Tag != "v7.3.0-alpha.0" || got.Version != "7.3.0-alpha.0" {
		t.Errorf("resolved %+v", got)
	}
}

// gh not there, not logged in, answering nonsense, or naming nothing: each is
// the operator's diagnosis, and each reaches them as gh's own words rather than
// as an exit status.
func TestWhatGhSaysReachesTheOperator(t *testing.T) {
	f := newFixture(t)
	f.fails("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets",
		"To get started with GitHub CLI, please run:  gh auth login")

	_, err := doctor.ResolveRelease(t.Context(), f.machine(), "")
	if err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Errorf("gh's own sentence did not reach the caller: %v", err)
	}
}

func TestAnAnswerThatIsNotAReleaseIsRefused(t *testing.T) {
	for name, answer := range map[string]string{
		"not JSON":     "Welcome to gh",
		"no tag":       `{"tagName":"","assets":[]}`,
		"empty output": ``,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.says("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets", answer)

			if _, err := doctor.ResolveRelease(t.Context(), f.machine(), ""); err == nil {
				t.Errorf("%q was taken for a release", answer)
			}
		})
	}
}

// A hub that cannot be reached, or will not list its nodes, leaves the plan
// complete and says so in what the plan leaves alone. Both halves: the login
// and the listing.
func TestAHubThatCannotBeAskedLeavesThePlanComplete(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatal(err)
	}
	target, err := doctor.ResolveRelease(t.Context(), f.machine(), "")
	if err != nil {
		t.Fatal(err)
	}

	// A hub that is not there at all.
	dead := httptest.NewServer(http.NewServeMux())
	address := dead.URL
	dead.Close()

	plan := doctor.PlanUpdateWithHub(t.Context(), f.machine(), installations, target,
		doctor.Hub{URL: address, Password: "x"})
	if !step(t, plan, doctor.Node).Changes {
		t.Error("the plan lost its steps because the hub was down")
	}
	if len(plan.LeftAlone) != 1 || !strings.Contains(plan.LeftAlone[0].Why, "could not be listed") {
		t.Errorf("the plan does not say the fleet could not be listed: %+v", plan.LeftAlone)
	}

	// And one that logs in and then will not list. The fleet route answers
	// 500 whatever the token says.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/hub/hello", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	mux.HandleFunc("POST /api/auth/password", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"token":"tok"}`))
	})
	mux.HandleFunc("GET /api/nodes", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	mux.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	sulking := httptest.NewServer(mux)
	t.Cleanup(sulking.Close)

	plan = doctor.PlanUpdateWithHub(t.Context(), f.machine(), installations, target,
		doctor.Hub{URL: sulking.URL, Password: "x"})
	if !step(t, plan, doctor.Node).Changes {
		t.Error("the plan lost its steps because the hub would not list its nodes")
	}
	if len(plan.LeftAlone) != 1 || !strings.Contains(plan.LeftAlone[0].Why, "could not be listed") {
		t.Errorf("the plan does not say the fleet could not be listed: %+v", plan.LeftAlone)
	}
}

// The app on macOS ships as a disk image, and a bundle nobody owns is
// installed from it by hand; one Homebrew's cask put there is a cask upgrade.
func TestTheAppOnMacOS(t *testing.T) {
	bundle := func(f *fixture) string {
		f.machineGOOS = "darwin"
		path := filepath.Join(f.root, "Applications", "Distributed.app")
		f.write(filepath.Join(path, "Contents", "Info.plist"), "")
		f.says("defaults read "+filepath.Join(path, "Contents", "Info")+" CFBundleShortVersionString", "7.1.0")

		return path
	}

	t.Run("dragged in", func(t *testing.T) {
		f := newFixture(t)
		bundle(f)
		release(t, f, "7.2.0", "distributed-app_7.2.0_darwin_amd64.dmg", "distributed-app_7.2.0_darwin_amd64.app.tar.gz")

		got := step(t, planFor(t, f), doctor.App)
		if got.Asset != "distributed-app_7.2.0_darwin_amd64.dmg" || got.Changes {
			t.Errorf("a dragged-in app is planned as %+v", got)
		}
	})

	t.Run("cask", func(t *testing.T) {
		f := newFixture(t)
		bundle(f)
		f.write(filepath.Join(f.root, "opt", "homebrew", "Caskroom", "distributed", ".keep"), "")
		release(t, f, "7.2.0", "distributed-app_7.2.0_darwin_amd64.dmg")

		got := step(t, planFor(t, f), doctor.App)
		if got.Owner != doctor.Homebrew || !strings.HasPrefix(got.Action, "brew upgrade --cask distributed") || !got.Changes {
			t.Errorf("a cask-installed app is planned as %+v", got)
		}
	})
}
