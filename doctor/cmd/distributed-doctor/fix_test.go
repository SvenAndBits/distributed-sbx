package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
)

// The `fix` verb's own contract, on the real machine.
//
// Restricted to a check id nothing produces, so the run applies nothing and
// what is exercised is the plumbing: arguments, the JSON document, and the exit
// status coming from the report afterwards rather than from what was done.
// The engine itself is tested against the fixture in doctor/fix_test.go; a
// command test that let repairs run on whatever machine the suite is on would
// be a test that changes the developer's machine.

func TestFixReportsTheMachineAfterwardsAsJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code, err := runWith(t.Context(), testMachine(), []string{"fix", "--json", "no.such.check"},
		&stdout, &stderr, strings.NewReader(""))
	if err != nil {
		t.Fatalf("fix --json: %v (stderr %s)", err, stderr.String())
	}

	var fixed doctor.Fixed
	if err := json.Unmarshal(stdout.Bytes(), &fixed); err != nil {
		t.Fatalf("the document is not JSON: %v\n%s", err, stdout.String())
	}

	if len(fixed.Outcomes) != 0 {
		t.Errorf("a run restricted to a check nothing produces did something: %+v", fixed.Outcomes)
	}
	if len(fixed.After.Results) == 0 {
		t.Fatal("no check ran afterwards, so there is nothing to conclude from")
	}

	want := map[doctor.Status]int{doctor.Pass: 0, doctor.Warn: 1, doctor.Fail: 2}[fixed.After.Worst()]
	if code != want {
		t.Errorf("exit %d for an afterwards whose worst is %s, want %d", code, fixed.After.Worst(), want)
	}
}

// Who agrees and who answers: --yes agrees, a terminal is asked, and nobody
// else is taken for a yes.
func TestFixWithoutATerminalHasNobodyToAsk(t *testing.T) {
	if options := answerers(false, false, strings.NewReader("y\n"), &bytes.Buffer{}); options.Confirm != nil || options.Answer != nil {
		t.Error("a pipe was taken for a person who can be asked")
	}

	options := answerers(true, false, strings.NewReader(""), &bytes.Buffer{})
	if options.Confirm == nil || !options.Confirm(doctor.FixPlan{}) {
		t.Error("--yes did not agree to the plan")
	}
	if options.Answer != nil {
		t.Error("--yes with no terminal has somebody to answer questions")
	}
}
