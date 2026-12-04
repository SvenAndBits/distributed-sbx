package doctor_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Planning an update, against a release recorded from GitHub.
//
// The release is the REST API's description of a real one, shortened to the
// fields the doctor reads and the assets these tests name, and served from a
// loopback server: the thing under test is the plan, and a plan asked for on a
// machine with no network would fail for a reason nobody asked about.

// release is a recorded release with the assets named, at the version given.
func release(t *testing.T, f *fixture, version string, assets ...string) {
	t.Helper()

	type asset struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	answer := struct {
		TagName string  `json:"tag_name"`
		Assets  []asset `json:"assets"`
	}{TagName: "v" + version}
	for _, name := range assets {
		answer.Assets = append(answer.Assets, asset{Name: name, Size: packageSize(name)})
	}

	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("record the release: %v", err)
	}
	f.releaseSays("", string(raw))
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
	f.releaseSays("v7.3.0-alpha.0",
		`{"tag_name":"v7.3.0-alpha.0","assets":[{"name":"distributed-node_7.3.0.alpha.0_amd64.deb","size":1}]}`)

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

// A named release is asked of GitHub by name; nothing is resolved from "latest"
// when the operator said which.
func TestANamedReleaseIsTheOneAskedFor(t *testing.T) {
	f := newFixture(t)
	f.releaseSays("v7.3.0-alpha.0", `{"tag_name":"v7.3.0-alpha.0","assets":[]}`)

	got, err := doctor.ResolveRelease(t.Context(), f.machine(), "v7.3.0-alpha.0")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.Tag != "v7.3.0-alpha.0" || got.Version != "7.3.0-alpha.0" {
		t.Errorf("resolved %+v", got)
	}
}

// A release GitHub refuses to describe — no such release, the anonymous rate
// limit — reaches the operator as the status and GitHub's own sentence.
func TestWhatGitHubSaysReachesTheOperator(t *testing.T) {
	for name, tc := range map[string]struct {
		tag    string
		status int
		body   string
		want   []string
	}{
		"no such release": {
			tag: "v0.0.1", status: http.StatusNotFound, body: `{"message":"Not Found"}`,
			want: []string{"404", "Not Found"},
		},
		"rate limited": {
			status: http.StatusForbidden,
			body:   `{"message":"API rate limit exceeded for 203.0.113.7."}`,
			want:   []string{"403", "API rate limit exceeded for 203.0.113.7."},
		},
		"no JSON body": {
			status: http.StatusBadGateway, body: "<html>bad gateway</html>",
			want: []string{"502"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.releaseRefused(tc.tag, tc.status, tc.body)

			_, err := doctor.ResolveRelease(t.Context(), f.machine(), tc.tag)
			if err == nil {
				t.Fatal("a refused question resolved a release")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error does not say %q: %v", want, err)
				}
			}
		})
	}
}

// A description of another release than the one named is refused: its
// packages would otherwise be downloaded and checked under the name asked for.
func TestAnAnswerAboutAnotherReleaseIsRefused(t *testing.T) {
	f := newFixture(t)
	f.releaseSays("v7.2.0", `{"tag_name":"v7.3.0","assets":[]}`)

	_, err := doctor.ResolveRelease(t.Context(), f.machine(), "v7.2.0")
	if err == nil || !strings.Contains(err.Error(), "asked about release v7.2.0 and described v7.3.0") {
		t.Errorf("a description of v7.3.0 was taken for v7.2.0: %v", err)
	}
}

// A server named in place of GitHub is asked only on loopback. Any other
// value is refused by the variable's name before a request is made, for the
// release and for its files alike.
func TestAServerInPlaceOfGitHubMustBeLoopback(t *testing.T) {
	for _, named := range []string{
		"https://releases.example.com", "http://192.0.2.7:8080", "ftp://127.0.0.1", "127.0.0.1:8080", "http://",
	} {
		t.Run(named, func(t *testing.T) {
			f := newFixture(t)
			m := f.machine()
			m.GitHub = named

			_, err := doctor.ResolveRelease(t.Context(), m, "")
			if err == nil || !strings.Contains(err.Error(), doctor.GitHubEnv) || !strings.Contains(err.Error(), "loopback") {
				t.Errorf("the release was resolved from %q: %v", named, err)
			}

			plan := doctor.Plan{Release: "v7.2.0", Steps: []doctor.Step{
				{Component: doctor.Node, Owner: doctor.Deb, Changes: true, Asset: "distributed-node_7.2.0_amd64.deb"},
			}}
			_, err = doctor.Update(t.Context(), m, nil, plan, doctor.UpdateOptions{Confirm: yes, Staging: t.TempDir()})
			if err == nil || !strings.Contains(err.Error(), doctor.GitHubEnv) {
				t.Errorf("an update downloaded from %q: %v", named, err)
			}
			if got := f.requested(); len(got) != 0 {
				t.Errorf("a request was made: %v", got)
			}
		})
	}

	for _, named := range []string{"http://localhost:1", "http://[::1]:1", "https://127.0.0.1:1"} {
		// Nothing listens on port 1: the request is made and fails to connect,
		// which is an error that does not name the variable.
		_, err := doctor.ResolveRelease(t.Context(), doctor.Machine{GitHub: named}, "")
		if err == nil || strings.Contains(err.Error(), doctor.GitHubEnv) {
			t.Errorf("the loopback server %q was refused by name: %v", named, err)
		}
	}
}

// A plan made against a server in place of GitHub names it, as a field and
// where a person reads the plan; a plan made against GitHub names none.
func TestAPlanNamesAServerInPlaceOfGitHub(t *testing.T) {
	f := newFixture(t)
	debNode(f, "7.1.0")
	release(t, f, "7.2.0", "distributed-node_7.2.0_amd64.deb")

	plan := planFor(t, f)
	if plan.Source != f.github.url {
		t.Errorf("the plan's source is %q, want %q", plan.Source, f.github.url)
	}
	var said strings.Builder
	if err := doctor.RenderPlan(&said, plan, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said.String(), "Release from "+f.github.url+"\n") {
		t.Errorf("the plan a person reads does not name the server:\n%s", said.String())
	}

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatal(err)
	}
	m := f.machine()
	m.GitHub = ""
	onGitHub := doctor.PlanUpdate(m, installations, doctor.Release{Tag: "v7.2.0", Version: "7.2.0"}, nil)
	said.Reset()
	if err := doctor.RenderPlan(&said, onGitHub, true); err != nil {
		t.Fatal(err)
	}
	if onGitHub.Source != "" || strings.Contains(said.String(), "Release from") {
		t.Errorf("a plan against GitHub names a server: %q\n%s", onGitHub.Source, said.String())
	}
}

func TestAnAnswerThatIsNotAReleaseIsRefused(t *testing.T) {
	for name, answer := range map[string]string{
		"not JSON":     "Welcome to GitHub",
		"no tag":       `{"tag_name":"","assets":[]}`,
		"empty output": ``,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.releaseSays("", answer)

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
