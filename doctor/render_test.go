package doctor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/creack/pty"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/wizard"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

func TestReportStyleHonorsOutputAndColorPreference(t *testing.T) {
	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = terminal.Close()
		_ = master.Close()
	})
	if err := pty.Setsize(terminal, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	s := styleFor(terminal)
	if !s.color {
		t.Fatalf("terminal style = %+v", s)
	}
	if painted := s.paint("32", "✓"); painted != "\x1b[32m✓\x1b[0m" {
		t.Errorf("unreadable or unclosed style: %q", painted)
	}
	if styleFor(&bytes.Buffer{}).color {
		t.Fatal("redirected output enables ANSI styling")
	}
	t.Setenv("NO_COLOR", "1")
	if styleFor(terminal).color {
		t.Fatal("NO_COLOR ignored")
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	if styleFor(terminal).color {
		t.Fatal("dumb terminal enables ANSI styling")
	}
}

// healthy is the mock's machine: a node as the operator, a system hub, the app.
func healthy() Report {
	return Report{
		Installations: []Installation{
			{
				Component: Node, Present: true, Version: "7.15.0", Service: &Service{Active: User, TurnedOn: []setup.Scope{User}},
				Runtime: &Runtime{Running: true, Version: "7.15.0", Connected: true},
			},
			{
				Component: Hubd, Present: true, Version: "7.15.0", Service: &Service{Active: System, TurnedOn: []setup.Scope{System}},
				Runtime: &Runtime{Running: true, Version: "7.15.0", Address: "127.0.0.1:29300"},
			},
			{Component: Doctor, Present: true, Version: "7.15.0"},
			{Component: App, Present: true, Version: "7.15.0"},
		},
		Results: []Result{
			{Status: Pass, Check: "node.runtime.reachable", Component: Node, Observed: "The node nod_abc is running.", Expected: "a running node answers"},
			{Status: Pass, Check: "install.version-skew", Component: Install, Observed: "All at 7.15.0.", Expected: "one version"},
		},
	}
}

func rendered(t *testing.T, report Report, verbose bool) string {
	t.Helper()

	var out bytes.Buffer
	if err := RenderCheck(&out, report, verbose); err != nil {
		t.Fatal(err)
	}

	return out.String()
}

func TestAHealthyMachineIsATableAndOneLine(t *testing.T) {
	want := "" +
		"  node  7.15.0  user service    running · connected\n" +
		"  hub   7.15.0  system service  running · 127.0.0.1:29300\n" +
		"  app   7.15.0\n" +
		"\n" +
		"✓ All good.\n"
	if got := rendered(t, healthy(), false); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFindingsAreWorstFirstWithWhatFixes(t *testing.T) {
	report := healthy()
	report.Installations[0].Runtime = &Runtime{}
	report.Installations[1].Runtime.Version = "7.14.0"
	report.Results = append(
		report.Results,
		Result{
			Status: Warn, Check: "hubd.runtime.version", Component: Hubd,
			Observed: "Version 7.15.0 is installed, but the hub still runs 7.14.0.",
			Repair:   &Repair{Command: "sudo systemctl restart distributed-hubd"},
		},
		Result{
			Status: Fail, Check: "node.runtime.reachable", Component: Node, Observed: "The node is not running.",
			Repair: &Repair{
				Command: "systemctl --user start distributed-node", Fix: "starts it",
				Apply: func(context.Context, Machine) error { return nil },
			},
		},
		Result{
			Status: Warn, Check: "app.hub.scheme", Component: App, Observed: "The app signs in over http://.",
			Repair: &Repair{What: "retype it"},
		},
	)

	want := "" +
		"  node  7.15.0  user service    stopped\n" +
		"  hub   7.15.0  system service  running 7.14.0 · 127.0.0.1:29300\n" +
		"  app   7.15.0\n" +
		"\n" +
		"✗ node  The node is not running.\n" +
		"        → distributed-doctor fix starts it.\n" +
		"! hub   Version 7.15.0 is installed, but the hub still runs 7.14.0.\n" +
		"        → sudo systemctl restart distributed-hubd\n" +
		"! app   The app signs in over http://.\n" +
		"\n" +
		"1 problem, 2 warnings. distributed-doctor fix repairs 1 of them.\n"
	got := rendered(t, report, false)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "hubd.runtime.version") {
		t.Error("a check id reached the human report")
	}
}

func TestWhatWasNotCheckedIsSaidAndIsNotAProblem(t *testing.T) {
	report := healthy()
	report.Installations[1].Runtime = nil
	report.Results = append(report.Results, notChecked(Hubd, "there is no terminal to ask"))

	got := rendered(t, report, false)
	for _, want := range []string{
		"  hub   7.15.0  system service  not checked\n",
		"– hub   Database not checked: it needs root and there is no terminal to ask.\n",
		"\n✓ No problems found in completed checks; 1 not checked.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if report.Worst() != Pass {
		t.Errorf("a skip raises the report to %s", report.Worst())
	}
}

func TestVerboseShowsEveryCheckWithWhatItExpected(t *testing.T) {
	report := healthy()
	report.Results[0].Evidence = []string{"up since noon"}

	got := rendered(t, report, true)
	for _, want := range []string{
		"✓ node  The node nod_abc is running.\n        want: a running node answers\n        also: up since noon\n",
		"✓ all   All at 7.15.0.\n",
		"\n✓ All good.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestRenderersReturnWriteErrors(t *testing.T) {
	failure := errors.New("closed output")
	for name, render := range map[string]func(io.Writer) error{
		"checks": func(w io.Writer) error { return RenderCheck(w, healthy(), false) },
		"fix plan": func(w io.Writer) error {
			return RenderFixPlan(w, FixPlan{Left: []Result{{Component: App, Repair: &Repair{What: "retype it"}}}}, true)
		},
		"fix outcome":     func(w io.Writer) error { return RenderFixOutcome(w, Outcome{Did: Applied}) },
		"update":          func(w io.Writer) error { return RenderUpdated(w, Updated{}, false) },
		"update progress": func(w io.Writer) error { return RenderUpdateProgress(w, Done{Did: Applied}) },
		"plan":            func(w io.Writer) error { return RenderPlan(w, Plan{}, true) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := render(brokenReportWriter{failure}); !errors.Is(err, failure) {
				t.Fatalf("write error lost: %v", err)
			}
		})
	}
}

type brokenReportWriter struct{ err error }

func (w brokenReportWriter) Write([]byte) (int, error) { return 0, w.err }

func TestTheFixPlanIsNumberedWithWhatEachCosts(t *testing.T) {
	plan := FixPlan{
		Steps: []FixStep{
			{Repair: &Repair{Step: "start the node"}},
			{Repair: &Repair{Step: "create /home/op/projects"}},
			{Repair: &Repair{Step: "turn off one of the two node services", Ask: &ask.Question{}, EndsTerminals: true}},
			{Repair: &Repair{Step: "restart the node", EndsTerminals: true}},
		},
		Left: []Result{{Component: App, Repair: &Repair{What: "point it at https://", Command: appReAdd}}},
	}

	var out bytes.Buffer
	if err := RenderFixPlan(&out, plan, true); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"The doctor will:\n" +
		"  1  start the node\n" +
		"  2  create /home/op/projects\n" +
		"  3  turn off one of the two node services  asks you · ends running terminals\n" +
		"  4  restart the node                       ends running terminals\n" +
		"\n" +
		"Left for you:\n" +
		"  app  Remove the profile in the app's Hubs dialog and add it again with the corrected address.\n"
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAFixOutcomeIsWhatWasDoneOrWhyNot(t *testing.T) {
	for _, tc := range []struct {
		outcome Outcome
		want    string
	}{
		{Outcome{Step: "restart the hub", Did: Applied, Why: "hub restarted"}, "✓ hub restarted\n"},
		{Outcome{Step: "restart the hub", Did: Failed, Why: "exit status 1"}, "✗ restart the hub: exit status 1\n"},
		{Outcome{Step: "enrol the node", Did: Skipped, Why: "interactive confirmation is unavailable"}, "– enrol the node: interactive confirmation is unavailable\n"},
	} {
		var out bytes.Buffer
		if err := RenderFixOutcome(&out, tc.outcome); err != nil {
			t.Fatal(err)
		}
		if out.String() != tc.want {
			t.Errorf("got %q, want %q", out.String(), tc.want)
		}
	}
}

// A plan nobody can agree to is what the doctor would do, and nothing more.
func TestAFixPlanNobodyCanAgreeToIsWhatWouldBeDone(t *testing.T) {
	var out bytes.Buffer
	if err := RenderFixPlan(&out, FixPlan{Steps: []FixStep{{Repair: &Repair{Step: "start the node"}}}}, false); err != nil {
		t.Fatal(err)
	}
	if want := "The doctor would:\n  1  start the node\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

// plan is the mock's update: every component a .deb, the hub a system service
// and the node the operator's, plus a component that is current and one the
// update cannot move.
func plan() Plan {
	return Plan{
		Release: "v7.15.0",
		Steps: []Step{
			{Component: Doctor, Installed: "7.14.0", Target: "7.15.0", Owner: Deb, Changes: true},
			{
				Component: Hubd, Installed: "7.14.0", Target: "7.15.0", Owner: Deb, Changes: true,
				Restarts: "system service", Cost: "database backed up first",
			},
			{
				Component: Node, Installed: "7.14.0", Target: "7.15.0", Owner: Deb, Changes: true,
				Restarts: "user service", Cost: "ends running terminals",
			},
			{Component: App, Installed: "7.15.0", Owner: Deb, Current: true, Action: "already at 7.15.0"},
		},
	}
}

func TestAnUpdatePlanIsWhereToAndARowPerComponent(t *testing.T) {
	var out bytes.Buffer
	if err := RenderPlan(&out, plan(), true); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"7.14.0 → 7.15.0\n" +
		"  doctor  apt\n" +
		"  hub     apt, restart system service  database backed up first\n" +
		"  node    apt, restart user service    ends running terminals\n"
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// What the update does not move is said, only when there is any: a component
// it cannot move, and the hub's other nodes.
func TestAnUpdatePlanSaysWhatItLeavesAlone(t *testing.T) {
	p := plan()
	p.Steps = append(p.Steps, Step{Component: Node, Owner: Container, Action: "a container: run a new one from the image tagged 7.15.0"})
	p.LeftAlone = []Aside{{Name: "node nod_b", Why: "connected, at 7.14.0"}}

	var out bytes.Buffer
	if err := RenderPlan(&out, p, false); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"Would update 7.14.0 → 7.15.0\n" +
		"  doctor  apt\n" +
		"  hub     apt, restart system service  database backed up first\n" +
		"  node    apt, restart user service    ends running terminals\n" +
		"\n" +
		"Left alone:\n" +
		"  node        a container: run a new one from the image tagged 7.15.0\n" +
		"  node nod_b  connected, at 7.14.0\n"
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestACurrentMachineHasNothingToUpdate(t *testing.T) {
	var out bytes.Buffer
	if err := RenderPlan(&out, Plan{Release: "v7.15.0", Steps: plan().Steps[3:]}, true); err != nil {
		t.Fatal(err)
	}
	if want := "Nothing to update to 7.15.0.\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestUpdateProgressIsWhatWasDone(t *testing.T) {
	for _, tc := range []struct {
		done Done
		want string
	}{
		{Done{Did: Applied, Why: "downloaded 4 packages, checked against SHA256SUMS"}, "✓ downloaded 4 packages, checked against SHA256SUMS\n"},
		{Done{Hubd, Applied, "database backed up to /var/lib/distributed-hubd/hub.db.before-7.15.0"}, "✓ hub database backed up to /var/lib/distributed-hubd/hub.db.before-7.15.0\n"},
		{Done{Node, Applied, "7.15.0"}, "✓ node 7.15.0\n"},
		{Done{Node, Failed, "E: Unable to lock"}, "✗ node: E: Unable to lock\n"},
	} {
		var out bytes.Buffer
		if err := RenderUpdateProgress(&out, tc.done); err != nil {
			t.Fatal(err)
		}
		if out.String() != tc.want {
			t.Errorf("got %q, want %q", out.String(), tc.want)
		}
	}
}

// After the update: where the files were kept when a step failed, then the
// report — or, on a handoff, only that the new doctor carries on.
func TestAfterAnUpdateIsTheReportOrTheHandoff(t *testing.T) {
	var out bytes.Buffer
	if err := RenderUpdated(&out, Updated{Staging: "/tmp/verified", After: healthy()}, false); err != nil {
		t.Fatal(err)
	}
	if want := "Verified packages kept in /tmp/verified.\n\n" + rendered(t, healthy(), false); out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}

	out.Reset()
	handoff := Updated{Plan: plan(), Handoff: "/usr/bin/distributed-doctor", After: healthy()}
	if err := RenderUpdated(&out, handoff, false); err != nil {
		t.Fatal(err)
	}
	if want := "\nhanding over to /usr/bin/distributed-doctor for the rest of v7.15.0\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

// brew moves to what the tap carries, and the plan claims no more.
func TestABrewPlanClaimsNoRelease(t *testing.T) {
	p := Plan{Release: "v7.15.0", Steps: []Step{{
		Component: Node, Installed: "7.14.0", Owner: Homebrew, Changes: true,
		Restarts: "brew service if running", Cost: "ends running terminals",
	}}}

	var out bytes.Buffer
	if err := RenderPlan(&out, p, true); err != nil {
		t.Fatal(err)
	}
	want := "" +
		"7.14.0 → what the tap carries\n" +
		"  node  brew, restart brew service if running  ends running terminals\n"
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestTheInstallReviewIsARowPerThingAndWhyItIsBlocked(t *testing.T) {
	var out bytes.Buffer
	rows := []wizard.Row{
		{Key: "install", Value: "distributed-hubd 7.15.0", Cost: "apt"},
		{Key: "node", Value: "user service, checkouts in ~/projects", Cost: "ends running terminals"},
	}
	if err := RenderReview(&out, rows, "This machine has no TPM2."); err != nil {
		t.Fatal(err)
	}

	want := "" +
		"  install  distributed-hubd 7.15.0                apt\n" +
		"  node     user service, checkouts in ~/projects  ends running terminals\n" +
		"\n✗ This machine has no TPM2.\n"
	if out.String() != want {
		t.Errorf("review:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestAfterAnInstallIsTheReportTheRecoveryCodeAndWhatNext(t *testing.T) {
	var out bytes.Buffer
	installed := Installed{RecoveryCode: "abcd-efgh", After: healthy()}
	if err := RenderInstalled(&out, installed, "open Distributed and sign in.", false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"✓ Installed. Checked afterwards:", "✓ All good.", "The hub's recovery code: abcd-efgh", "Next: open Distributed and sign in."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}

	// A failed install has no report to show and nothing to do next, but the
	// recovery code its hub setup showed once is not lost.
	out.Reset()
	installed.Done = []Done{{Component: Hubd, Did: Failed, Why: "distributed-hubd password: exit status 1"}}
	if err := RenderInstalled(&out, installed, "open Distributed and sign in.", false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "abcd-efgh") || strings.Contains(got, "Installed.") || strings.Contains(got, "Next:") {
		t.Errorf("after a failure:\n%s", got)
	}
}
