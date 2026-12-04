package doctor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
)

// The Claude Desktop helper, as the doctor finds and checks it on a Mac.

const helperHub = "https://hub.example.com"

// brewHelper installs distributed-claude-desktop as Homebrew does on Apple
// Silicon: a Cellar binary behind the stable bin symlink.
func brewHelper(t *testing.T, f *fixture, version string) string {
	t.Helper()

	f.machineGOOS, f.machineArch = "darwin", "arm64"
	prefix := filepath.Join(f.root, "opt", "homebrew")
	f.write(filepath.Join(prefix, "Cellar", "distributed-claude-desktop", version, "bin", "distributed-claude-desktop"), "#!/bin/sh\n")
	path := filepath.Join(prefix, "bin", "distributed-claude-desktop")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../Cellar/distributed-claude-desktop/"+version+"/bin/distributed-claude-desktop", path); err != nil {
		t.Fatal(err)
	}
	if f.onPath == nil {
		f.onPath = map[string]string{}
	}
	f.onPath["distributed-claude-desktop"] = path
	f.says(path+" --version", version)

	return path
}

// helperStatus arranges what `status --json` prints, as the helper prints it:
// a login, or only loggedIn false with exit status 1 when there is none or it
// has ended.
func helperStatus(t *testing.T, f *fixture, path string, expires time.Time, include bool) {
	t.Helper()

	line := path + " status --json"
	if expires.IsZero() {
		f.fails(line, "{\"loggedIn\":false}\ndistributed-claude-desktop: read the status: not logged in: run distributed-claude-desktop login --hub <url>")

		return
	}
	expired := !time.Now().Before(expires)
	raw, err := json.Marshal(map[string]any{
		"loggedIn": !expired, "hub": helperHub, "expires": expires, "expired": expired, "topics": 2, "include": include,
	})
	if err != nil {
		t.Fatal(err)
	}
	if expired {
		f.fails(line, string(raw)+"\ndistributed-claude-desktop: the hub login has expired: run distributed-claude-desktop login")

		return
	}
	f.says(line, string(raw))
}

func helperService(f *fixture, running bool) {
	f.says("brew services info distributed-claude-desktop --json",
		`[{"name":"distributed-claude-desktop","running":`+map[bool]string{true: "true", false: "false"}[running]+`}]`)
}

func TestAnAbsentHelperIsNoFinding(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS = "darwin"

	report := f.check()

	for _, result := range report.Results {
		if result.Component == doctor.ClaudeDesktop {
			t.Errorf("a finding about an absent helper: %s %s", result.Check, result.Observed)
		}
	}
	found := false
	for _, installation := range report.Installations {
		if installation.Component == doctor.ClaudeDesktop {
			found = true
			if installation.Present {
				t.Errorf("the helper is reported as installed: %+v", installation)
			}
		}
	}
	if !found {
		t.Error("the helper is missing from the installations, instead of being reported as not installed")
	}
}

func TestAHealthyHelperPasses(t *testing.T) {
	f := newFixture(t)
	path := brewHelper(t, f, "7.2.0")
	helperStatus(t, f, path, time.Now().Add(20*24*time.Hour), true)
	helperService(f, true)

	report := f.check()

	for _, check := range []string{"claude-desktop.login", "claude-desktop.ssh-include", "claude-desktop.service"} {
		wantStatus(t, result(t, report, check), doctor.Pass)
	}
	if got := result(t, report, "claude-desktop.login").Observed; !strings.Contains(got, helperHub) {
		t.Errorf("the login result does not name the hub: %s", got)
	}
	installation := installation(t, f, doctor.ClaudeDesktop)
	if installation.Owner != doctor.Homebrew || installation.Package != "distributed-claude-desktop" {
		t.Errorf("the helper's owner: %+v", installation)
	}
}

func TestAHelperThatIsNotLoggedInIsAWarningWithTheCommand(t *testing.T) {
	f := newFixture(t)
	path := brewHelper(t, f, "7.2.0")
	helperStatus(t, f, path, time.Time{}, false)
	helperService(f, true)

	report := f.check()

	got := result(t, report, "claude-desktop.login")
	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || !strings.Contains(got.Repair.What, "distributed-claude-desktop login --hub") {
		t.Errorf("the repair does not name the login command: %+v", got.Repair)
	}
	if _, found := report.Find("claude-desktop.ssh-include"); found {
		t.Error("the Include block was checked for a helper with no login")
	}
}

func TestAnExpiringOrEndedHelperLoginIsAWarningNamingTheDate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expires time.Time
		says    string
	}{
		{"expiring", time.Now().Add(2 * 24 * time.Hour), "ends on"},
		{"ended", time.Now().Add(-time.Hour), "ended on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			path := brewHelper(t, f, "7.2.0")
			helperStatus(t, f, path, tc.expires, true)
			helperService(f, true)

			got := result(t, f.check(), "claude-desktop.login")

			wantStatus(t, got, doctor.Warn)
			date := tc.expires.Local().Format("2006-01-02")
			if !strings.Contains(got.Observed, tc.says+" "+date) {
				t.Errorf("the warning does not name the date %s: %s", date, got.Observed)
			}
			if got.Repair == nil || got.Repair.Command != "distributed-claude-desktop login --hub "+helperHub {
				t.Errorf("the repair is not the login to the same hub: %+v", got.Repair)
			}
		})
	}
}

func TestAMissingIncludeBlockIsAWarning(t *testing.T) {
	f := newFixture(t)
	path := brewHelper(t, f, "7.2.0")
	helperStatus(t, f, path, time.Now().Add(20*24*time.Hour), false)
	helperService(f, true)

	got := result(t, f.check(), "claude-desktop.ssh-include")

	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Command != "distributed-claude-desktop login --hub "+helperHub {
		t.Errorf("the repair is not the login that adds the block: %+v", got.Repair)
	}
}

func TestAStoppedHelperServiceIsAWarning(t *testing.T) {
	f := newFixture(t)
	path := brewHelper(t, f, "7.2.0")
	helperStatus(t, f, path, time.Now().Add(20*24*time.Hour), true)
	helperService(f, false)

	got := result(t, f.check(), "claude-desktop.service")

	wantStatus(t, got, doctor.Warn)
	if got.Repair == nil || got.Repair.Command != "brew services start distributed-claude-desktop" {
		t.Errorf("the repair does not start the service: %+v", got.Repair)
	}
}

func TestAHelperAtAnotherVersionIsASkew(t *testing.T) {
	f := newFixture(t)
	path := brewHelper(t, f, "7.1.0")
	helperStatus(t, f, path, time.Now().Add(20*24*time.Hour), true)
	helperService(f, true)
	doctorPath := filepath.Join(f.root, "usr", "bin", "distributed-doctor")
	f.write(doctorPath, "#!/bin/sh\n")
	f.says(doctorPath+" --version", "7.2.0")
	f.says("dpkg -S "+doctorPath, "")

	got := result(t, f.check(), "install.version-skew")

	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "claude-desktop at 7.1.0") {
		t.Errorf("the skew does not name the helper: %s", got.Observed)
	}
}

func TestUpdateMovesAnInstalledHelperThroughBrew(t *testing.T) {
	f := newFixture(t)
	brewHelper(t, f, "7.1.0")
	release(t, f, "7.2.0", "distributed-claude-desktop_7.2.0_darwin_arm64.tar.gz")
	f.says("brew trust svenandbits/distributed-sbx", "")
	f.says("brew upgrade distributed-claude-desktop", "")
	helperService(f, true)
	f.says("brew services restart distributed-claude-desktop", "")

	plan := planFor(t, f)
	if got := step(t, plan, doctor.ClaudeDesktop); got.Action != "brew upgrade distributed-claude-desktop" || !got.Changes {
		t.Fatalf("the helper's step: %+v", got)
	}

	u, err := updated(t, f, doctor.UpdateOptions{Confirm: yes})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if d := done(t, u, doctor.ClaudeDesktop); d.Did != doctor.Applied {
		t.Errorf("the helper was not moved: %s %s", d.Did, d.Why)
	}
	want := []string{
		"brew upgrade distributed-claude-desktop",
		"brew services info distributed-claude-desktop --json",
		"brew services restart distributed-claude-desktop",
	}
	// The check after the update asks brew about the service again.
	if got := f.askedOf(want...); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("brew was told, in order:\n  %v\nwant first:\n  %v", got, want)
	}
}

func TestUpdateLeavesOutAHelperThatIsNotInstalled(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS, f.machineArch = "darwin", "arm64"
	release(t, f, "7.2.0", "distributed-claude-desktop_7.2.0_darwin_arm64.tar.gz")

	for _, got := range planFor(t, f).Steps {
		if got.Component == doctor.ClaudeDesktop {
			t.Errorf("the plan has a step for a helper that is not installed: %+v", got)
		}
	}
}
