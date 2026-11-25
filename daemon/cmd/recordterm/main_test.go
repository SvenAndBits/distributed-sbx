package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What this command is, is a command line in front of the pty package. So
// what is worth testing is the command line: that a program named after `--`
// is the one recorded, that its own flags reach it rather than being read here,
// and that the two ways of getting it wrong are refused rather than guessed at.
//
// A real program on a real PTY, because that is the only thing that produces a
// recording — and the point of recording through the daemon's own pty
// package is that the fixture is exactly what the daemon would have seen.

func TestItRecordsWhatTheProgramDrew(t *testing.T) {
	out := filepath.Join(t.TempDir(), "recorded.raw")

	// 200ms is enough because the recording no longer depends on the recorder
	// being quick: it is subscribed before the program can draw, so the only
	// thing the settle timer still races is a program slow to write its first
	// byte — and this one writes before it does anything else. If that were
	// ever lost, `capture` refuses an empty recording, so it fails saying so
	// rather than asserting against nothing.

	var stdout, stderr bytes.Buffer
	err := run([]string{
		"--out", out,
		"--settle", "200ms",
		"--", "sh", "-c", "printf 'drawn by the program'",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stderr.String())
	}

	recorded, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read the recording: %v", err)
	}
	if !strings.Contains(string(recorded), "drawn by the program") {
		t.Errorf("recorded %q, want what the program drew", recorded)
	}
	if !strings.Contains(stdout.String(), out) {
		t.Errorf("said %q, want it to name the file it wrote", stdout.String())
	}
}

// The flags after `--` belong to the program being recorded, and reach it. The
// program prints back what it was handed, so the recording is the evidence —
// and the flag chosen is one of this command's own, which is the case that
// would go wrong.
func TestTheProgramKeepsItsOwnFlags(t *testing.T) {
	out := filepath.Join(t.TempDir(), "recorded.raw")

	var stdout, stderr bytes.Buffer
	err := run([]string{
		"--out", out,
		"--settle", "200ms",
		"--", "sh", "-c", "printf 'given %s' \"$1\"", "sh", "--settle",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stderr.String())
	}

	recorded, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read the recording: %v", err)
	}
	if !strings.Contains(string(recorded), "given --settle") {
		t.Errorf("recorded %q, want the flag to have reached the program", recorded)
	}
}

// Without the `--`, pflag reads the program's flags as this command's. stdlib
// flag stopped at the first non-flag word and did not, so this is the one place
// the move to cobra could quietly change a recording rather than fail.
func TestACommandWithoutTheDoubleDashIsRefused(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run([]string{
		"--out", filepath.Join(t.TempDir(), "recorded.raw"),
		"true", "--settle", "300ms",
	}, &stdout, &stderr)

	if err == nil {
		t.Fatal("the command was accepted with its flags read as ours")
	}
	if !strings.Contains(err.Error(), "--") {
		t.Errorf("error = %v, want it to say what is missing", err)
	}
}

func TestTheFileToWriteAndTheProgramAreBothRequired(t *testing.T) {
	for name, args := range map[string][]string{
		"no --out":   {"--", "true"},
		"no program": {"--out", filepath.Join(t.TempDir(), "recorded.raw")},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if err := run(args, &stdout, &stderr); err == nil {
				t.Fatalf("%v was accepted, want a refusal", args)
			}
		})
	}
}

// A program that draws nothing leaves no recording, and that is said rather
// than written. A zero-byte fixture is not a fixture, and the golden test it
// feeds would go on passing while testing nothing at all.
func TestAProgramThatDrawsNothingIsNotWrittenDown(t *testing.T) {
	out := filepath.Join(t.TempDir(), "recorded.raw")

	var stdout, stderr bytes.Buffer
	err := run([]string{"--out", out, "--settle", "200ms", "--", "true"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("an empty recording was accepted")
	}
	if !strings.Contains(err.Error(), "produced no terminal output") {
		t.Errorf("error = %v, want it to report no terminal output", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("the file was written anyway: %v", err)
	}
}
