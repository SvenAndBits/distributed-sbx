package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The command's own contract, as distinct from the checks': what it exits with,
// and that `--json` is a document another program can read.
//
// These run against whatever machine the suite is on, and that is deliberate
// rather than a compromise: what is asserted is the contract rather than the
// findings — a report decodes, its conclusion matches the exit status, and
// every result is one of the four statuses. A machine with nothing installed
// and a machine with everything installed both satisfy that. The one thing
// they do not do is run anything as root: testMachine refuses, so a system
// service on the suite's machine reads as not checked.

// testMachine is the real machine, except that sudo refuses everything, the
// way `sudo -n` does with no password cached.
func testMachine() doctor.Machine {
	return doctor.Machine{Interact: refusingSudo}
}

func refusingSudo(_ context.Context, _ io.Reader, stderr io.Writer, _ string, _ ...string) (string, error) {
	if stderr != nil {
		_, _ = io.WriteString(stderr, "sudo: a password is required")
	}

	return "", sudoExit{}
}

// sudoExit is sudo's own refusal, as exec reports it.
type sudoExit struct{}

func (sudoExit) Error() string { return "exit status 1" }

func (sudoExit) ExitCode() int { return 1 }

func TestTheJSONReportIsADocumentAndItsConclusionIsTheExitStatus(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code, err := runWith(t.Context(), testMachine(), []string{"check", "--json"}, &stdout, &stderr, strings.NewReader(""))
	if err != nil {
		t.Fatalf("check --json: %v (stderr: %s)", err, stderr.String())
	}

	var report doctor.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, stdout.String())
	}

	// A precondition, not a description of the machine this happens to run on.
	// `Discover` always returns every component, so asserting on Installations
	// alone can never fail — and the loop below would then be checking its
	// invariants against however many results the machine happened to produce.
	if len(report.Results) == 0 {
		t.Fatal("no check ran at all")
	}

	// The one finding every machine produces, whatever is installed on it, so
	// the invariants below are asserted against something rather than possibly
	// against nothing.
	if _, ok := report.Find("install.version-skew"); !ok {
		t.Error("the machine-wide version check did not run")
	}

	for _, result := range report.Results {
		switch result.Status {
		case doctor.Pass, doctor.Warn, doctor.Fail, doctor.Skip:
		default:
			t.Errorf("%s has status %q, which is not one of the four", result.Check, result.Status)
		}

		if result.Check == "" || result.Observed == "" || result.Expected == "" {
			t.Errorf("%+v is missing one of check, observed or expected", result)
		}

		// A passing check has nothing to repair, and a repair says what to do.
		if result.Status == doctor.Pass && result.Repair != nil {
			t.Errorf("%s passed and proposes a repair anyway", result.Check)
		}
		if result.Repair != nil && result.Repair.What == "" {
			t.Errorf("%s proposes a repair that says nothing", result.Check)
		}

		// No command has a hole in it for the operator to fill.
		if result.Repair != nil && strings.ContainsAny(result.Repair.Command, "<>") {
			t.Errorf("%s proposes a line with a placeholder: %q", result.Check, result.Repair.Command)
		}

		// A command that asks for root while the repair says none is needed is
		// wrong in one direction or the other, and both directions matter: it
		// either sends somebody to sudo a change to their own home, or it
		// under-reports what carrying the repair out actually takes.
		//
		// Only this direction is asserted. The reverse is legitimate — the
		// repair for two units being on offers the user-scope line first and
		// the system one after it, and needs privilege for one of them.
		if result.Repair != nil &&
			strings.HasPrefix(result.Repair.Command, "sudo ") && !result.Repair.NeedsPrivilege {
			t.Errorf("%s asks for sudo and reports that no privilege is needed: %q",
				result.Check, result.Repair.Command)
		}

		// A repair naming the doctor names `fix` or `update`, never another
		// way to run the doctor itself.
		if result.Repair != nil && strings.Contains(result.Repair.Command, "distributed-doctor") &&
			!strings.HasPrefix(result.Repair.Command, "distributed-doctor fix ") &&
			result.Repair.Command != "distributed-doctor update" {
			t.Errorf("%s proposes %q, which is not a repair", result.Check, result.Repair.Command)
		}
	}

	want := map[doctor.Status]int{doctor.Pass: 0, doctor.Warn: 1, doctor.Fail: 2}[report.Worst()]
	if code != want {
		t.Errorf("exit %d for a report whose worst is %s, want %d", code, report.Worst(), want)
	}
}

func TestTheReportListsEveryComponentWhetherOrNotItIsHere(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if _, err := runWith(t.Context(), testMachine(), []string{"check", "--json"}, &stdout, &stderr,
		strings.NewReader("")); err != nil {
		t.Fatalf("check --json: %v (stderr: %s)", err, stderr.String())
	}

	var report doctor.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, stdout.String())
	}

	// Absence is an answer: every component is listed, present or not, so a
	// reader never has to tell "not installed" from "not looked at".
	found := map[doctor.Component]bool{}
	for _, installation := range report.Installations {
		found[installation.Component] = true
	}
	for _, component := range []doctor.Component{
		doctor.Node, doctor.Hubd, doctor.App, doctor.Doctor,
	} {
		if !found[component] {
			t.Errorf("the report does not mention %s at all", component)
		}
	}
}

// The privileged child answers with a report and nothing else on stdout, which
// is what the operator's check reads.
func TestTheSystemCheckIsAReport(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code, err := runWith(t.Context(), testMachine(), []string{"check-system", "--json"}, &stdout, &stderr,
		strings.NewReader(""))
	if err != nil || code != exitPass {
		t.Fatalf("check-system: exit %d, %v (stderr: %s)", code, err, stderr.String())
	}

	var report doctor.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, stdout.String())
	}
}

func TestAVerbThisBinaryDoesNotHave(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code, err := runWith(t.Context(), testMachine(), []string{"repair-everything"}, &stdout, &stderr, strings.NewReader(""))
	if err == nil {
		t.Fatal("an unknown verb succeeded")
	}
	if code != exitTrouble {
		t.Errorf("an unknown verb exits %d, want %d — it is not a finding about the machine", code, exitTrouble)
	}
}

func TestTheVersionIsTheOneBuiltIn(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if _, err := runWith(t.Context(), testMachine(), []string{"--version"}, &stdout, &stderr, strings.NewReader("")); err != nil {
		t.Fatalf("--version: %v", err)
	}

	if !strings.Contains(stdout.String(), version) {
		t.Errorf("--version printed %q, want it to contain %q", stdout.String(), version)
	}
}

// A machine whose only daemon runs as its own system user, with nothing cached
// for sudo: the hub is not checked, everything else passes, and the command
// exits 0 — a skip is a fact about the run, not about the machine.
func TestPassesAndSkipsExitZero(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{
		"usr/bin/distributed-hubd", "usr/bin/distributed-doctor",
		"usr/lib/systemd/system/distributed-hubd.service",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	answers := map[string]string{
		"systemctl is-enabled distributed-hubd": "enabled",
		"systemctl is-active distributed-hubd":  "active",
	}
	for _, name := range []string{"distributed-hubd", "distributed-doctor"} {
		answers[filepath.Join(root, "usr/bin", name)+" --version"] = "7.2.0"
	}
	uid := 1000
	m := doctor.Machine{
		Host: setup.Host{
			Root: root, Home: filepath.Join(root, "home"), GOOS: "linux", Euid: &uid,
			Run: func(_ context.Context, name string, args ...string) (string, error) {
				said, ok := answers[strings.Join(append([]string{name}, args...), " ")]
				if !ok {
					return "", errors.New("not arranged")
				}

				return said, nil
			},
		},
		Look:     func(string) (string, error) { return "", os.ErrNotExist },
		Interact: refusingSudo,
	}

	var stdout, stderr bytes.Buffer
	code, err := runWith(t.Context(), m, []string{"check", "--json"}, &stdout, &stderr, strings.NewReader(""))
	if err != nil {
		t.Fatalf("check: %v (stderr %s)", err, stderr.String())
	}

	var report doctor.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("the report is not JSON: %v\n%s", err, stdout.String())
	}
	if got, ok := report.Find("hubd.privileged"); !ok || got.Status != doctor.Skip {
		t.Fatalf("the system hub was not reported as not checked: %+v", report.Results)
	}
	for _, result := range report.Results {
		if result.Status != doctor.Pass && result.Status != doctor.Skip {
			t.Fatalf("precondition: %s is %s, so this is not a report of passes and skips", result.Check, result.Status)
		}
	}
	if code != exitPass {
		t.Errorf("passes and a skip exit %d, want %d", code, exitPass)
	}
}
