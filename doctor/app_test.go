package doctor_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
)

// The desktop application's hubs, read out of the profiles.json its main
// process keeps in the Electron profile.
//
// testdata/profiles.json is the file in the shape app/ writes: an active host
// and two profiles, the first the one migrated from the address the app held
// before it had profiles.

// storedHubs is what testdata/profiles.json holds.
var storedHubs = []doctor.HubProfile{
	{Alias: "Local", URL: "http://127.0.0.1:29300"},
	{Alias: "Home", URL: "https://reparium.eu"},
}

// debApp is the packaged application at /opt, as the .deb puts it, with
// testdata/profiles.json in its profile under the operator's home.
func debApp(t *testing.T, f *fixture) {
	t.Helper()

	path := filepath.Join(f.root, "opt", "Distributed", "distributed-app")
	f.write(path, "#!/bin/sh\n")
	f.says("dpkg -S "+path, "distributed-app: "+path)
	f.says("dpkg-query -W -f=${Version} distributed-app", "7.2.0")
	for _, scope := range []string{"", "--user "} {
		for _, unit := range []string{"distributed-node", "distributed-hubd"} {
			f.says("systemctl "+scope+"is-enabled "+unit, "disabled")
			f.says("systemctl "+scope+"is-active "+unit, "inactive")
		}
	}

	profile(t, f, filepath.Join(f.home, ".config", "Distributed"))
}

// profile copies testdata/profiles.json to where the application keeps it.
func profile(t *testing.T, f *fixture, dir string) {
	t.Helper()

	content, err := os.ReadFile(filepath.Join("testdata", "profiles.json"))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	f.write(filepath.Join(dir, "profiles.json"), string(content))
}

// profiles replaces the Linux application's profiles.json with content.
func profiles(f *fixture, content string) {
	f.write(filepath.Join(f.home, ".config", "Distributed", "profiles.json"), content)
}

// schemeResults is every app.hub.scheme result, one per profile.
func schemeResults(report doctor.Report) []doctor.Result {
	var found []doctor.Result
	for _, result := range report.Results {
		if result.Check == "app.hub.scheme" {
			found = append(found, result)
		}
	}

	return found
}

func TestTheAppsHubsAreReadOutOfItsProfile(t *testing.T) {
	f := newFixture(t)
	debApp(t, f)

	app := installation(t, f, doctor.App)
	if !slices.Equal(app.Hubs, storedHubs) || app.HubTrouble != "" {
		t.Fatalf("the application's hubs read as %+v (%s), want %+v", app.Hubs, app.HubTrouble, storedHubs)
	}

	got := schemeResults(f.check())
	if len(got) != len(storedHubs) {
		t.Fatalf("%d app.hub.scheme results, want one per profile: %+v", len(got), got)
	}
	for i, result := range got {
		wantStatus(t, result, doctor.Pass)
		if !strings.Contains(result.Observed, `"`+storedHubs[i].Alias+`"`) {
			t.Errorf("the result does not name its profile %s: %s", storedHubs[i].Alias, result.Observed)
		}
	}
}

func TestTheAppsProfileOnMacOS(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS = "darwin"
	path := filepath.Join(f.root, "Applications", "Distributed.app")
	f.write(filepath.Join(path, "Contents", "Info.plist"), "")
	f.says("defaults read "+filepath.Join(path, "Contents", "Info")+" CFBundleShortVersionString", "7.2.0")
	profile(t, f, filepath.Join(f.home, "Library", "Application Support", "Distributed"))

	if app := installation(t, f, doctor.App); !slices.Equal(app.Hubs, storedHubs) {
		t.Errorf("the application's hubs on macOS read as %+v (%s)", app.Hubs, app.HubTrouble)
	}
}

// An application that has not run since it gained profiles has no
// profiles.json, and that is not a fault.
func TestAnAppWithNoProfilesFile(t *testing.T) {
	f := newFixture(t)
	debApp(t, f)
	if err := os.RemoveAll(filepath.Join(f.home, ".config", "Distributed")); err != nil {
		t.Fatal(err)
	}

	app := installation(t, f, doctor.App)
	if len(app.Hubs) != 0 || app.HubTrouble != "" {
		t.Errorf("an application with no profiles file reads as %+v (%s)", app.Hubs, app.HubTrouble)
	}
	got := result(t, f.check(), "app.hub.scheme")
	wantStatus(t, got, doctor.Pass)
	if !strings.Contains(got.Observed, "Add one in its Hubs dialog") {
		t.Errorf("the pass does not say what happens next: %s", got.Observed)
	}
}

// An operator who removed every profile has a file with an empty list, which
// reads the same as no file.
func TestAnAppWithAnEmptyProfileList(t *testing.T) {
	f := newFixture(t)
	debApp(t, f)
	profiles(f, `{"active":null,"profiles":[]}`)

	app := installation(t, f, doctor.App)
	if len(app.Hubs) != 0 || app.HubTrouble != "" {
		t.Errorf("an empty profile list reads as %+v (%s)", app.Hubs, app.HubTrouble)
	}
	wantStatus(t, result(t, f.check(), "app.hub.scheme"), doctor.Pass)
}

// A profiles file that is there and cannot be parsed is a failure that names
// it, and is never taken for "no hubs".
func TestAProfilesFileThatCannotBeParsedIsNotTakenForEmpty(t *testing.T) {
	f := newFixture(t)
	debApp(t, f)
	profiles(f, `{"active":"distributed","profiles":[`)

	app := installation(t, f, doctor.App)
	path := filepath.Join(f.home, ".config", "Distributed", "profiles.json")
	if len(app.Hubs) != 0 || !strings.Contains(app.HubTrouble, path) {
		t.Errorf("a malformed profiles file reads as %+v (%s)", app.Hubs, app.HubTrouble)
	}
	wantStatus(t, result(t, f.check(), "app.hub.scheme"), doctor.Fail)
}

// The scheme check, on addresses a profile could hold.
func TestTheAppsHubScheme(t *testing.T) {
	cases := map[string]struct {
		hub  string
		want doctor.Status
	}{
		"https anywhere":                   {"https://hub.example.test", doctor.Pass},
		"http on this machine":             {"http://127.0.0.1:29300", doctor.Pass},
		"http on another loopback address": {"http://127.0.0.2:29300", doctor.Pass},
		"http on a .localhost name":        {"http://hub.localhost:29300", doctor.Pass},
		"http on IPv6 loopback":            {"http://[::1]:29300", doctor.Pass},
		"http across the network":          {"http://hub.example.test", doctor.Fail},
		"neither":                          {"ftp://hub.example.test", doctor.Fail},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			debApp(t, f)
			profiles(f, `{"active":"distributed","profiles":[`+
				`{"host":"distributed","url":"`+tc.hub+`","alias":"Work","color":"violet"}]}`)

			got := result(t, f.check(), "app.hub.scheme")
			wantStatus(t, got, tc.want)
			if tc.want == doctor.Fail && (got.Repair == nil || !strings.Contains(got.Repair.Command, "Hubs dialog")) {
				t.Errorf("the failure does not say to add the profile again: %+v", got.Repair)
			}
			if name == "http across the network" && !strings.Contains(got.Repair.What, "https://hub.example.test") {
				t.Errorf("the failure does not name the https address to add: %+v", got.Repair)
			}
		})
	}
}
