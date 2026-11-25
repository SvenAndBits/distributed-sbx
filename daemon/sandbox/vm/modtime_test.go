package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The command the guest runs quotes every name it was given, so a filename
// carrying shell syntax is one word rather than a parse. The proof is the
// real thing: a POSIX shell runs the command against a real directory of
// those names and answers a time for each.
func TestModTimesCommandSurvivesNamesThatAreShellSyntax(t *testing.T) {
	requireGNUStat(t)

	names := trickyNames()

	dir := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatalf("seeding %q: %v", name, err)
		}
	}

	out, err := exec.CommandContext(t.Context(), "sh", "-c", modTimesCommand(dir, names)).Output()
	if err != nil {
		t.Fatalf("running the command: %v", err)
	}

	times := parseModTimes(string(out))
	for _, name := range names {
		if times[name].IsZero() {
			t.Errorf("%q carries no time; the command answered %q", name, out)
		}
	}
	if len(times) != len(names) {
		t.Errorf("answered %d names, want %d: %v", len(times), len(names), times)
	}
}

// The directory itself is quoted too — a browser rooted somewhere with a
// space or a quote in its path is an ordinary case, not an exotic one.
func TestModTimesCommandQuotesTheDirectory(t *testing.T) {
	requireGNUStat(t)

	dir := filepath.Join(t.TempDir(), "a dir's name")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("making the directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("seeding a.txt: %v", err)
	}

	out, err := exec.CommandContext(t.Context(), "sh", "-c",
		modTimesCommand(dir, []string{"a.txt"})).Output()
	if err != nil {
		t.Fatalf("running the command: %v", err)
	}
	if times := parseModTimes(string(out)); times["a.txt"].IsZero() {
		t.Fatalf("a.txt carries no time; the command answered %q", out)
	}
}

// An entry that went away between the listing and the stat costs its own date
// and nothing else: the shell still frames its name, with an empty field
// behind it.
func TestModTimesCommandKeepsThePairsAroundAMissingEntry(t *testing.T) {
	requireGNUStat(t)

	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatalf("seeding %q: %v", name, err)
		}
	}

	out, err := exec.CommandContext(t.Context(), "sh", "-c",
		modTimesCommand(dir, []string{"a.txt", "gone.txt", "b.txt"})).Output()
	if err != nil {
		t.Fatalf("running the command: %v", err)
	}

	times := parseModTimes(string(out))
	if len(times) != 2 || times["a.txt"].IsZero() || times["b.txt"].IsZero() {
		t.Fatalf("answered %v, want a.txt and b.txt only", times)
	}
}

// The seconds field arrives with stat's own trailing newline on it, and a
// name with a newline in it is still one field.
func TestParseModTimesTrimsTheNewlineStatLeaves(t *testing.T) {
	times := parseModTimes("a.txt\x001757160000\n\x00odd\nname\x001757160001\n\x00")

	if got, want := times["a.txt"], time.Unix(1757160000, 0).UTC(); !got.Equal(want) {
		t.Errorf("a.txt = %v, want %v", got, want)
	}
	if got, want := times["odd\nname"], time.Unix(1757160001, 0).UTC(); !got.Equal(want) {
		t.Errorf("the newline-bearing name = %v, want %v", got, want)
	}
	if len(times) != 2 {
		t.Errorf("parsed %d entries, want 2: %v", len(times), times)
	}
	if got := times["a.txt"].Location(); got != time.UTC {
		t.Errorf("a.txt is in %v, want UTC", got)
	}
}

// What the parser leaves out is what it was not told: the empty field the
// shell prints for an entry stat could not answer for, anything that is not a
// number, and a trailing name with nothing behind it. Those entries keep a
// zero ModTime.
func TestParseModTimesLeavesOutWhatItWasNotTold(t *testing.T) {
	for name, out := range map[string]string{
		"empty":                "",
		"only a NUL":           "\x00",
		"a dangling name":      "gone.txt\x00",
		"an unanswered entry":  "gone.txt\x00\n\x00",
		"a non-numeric field":  "a.txt\x00?\n\x00",
		"a stat error message": "a.txt\x00can't stat\n\x00",
	} {
		if times := parseModTimes(out); len(times) != 0 {
			t.Errorf("%s parsed to %v, want nothing", name, times)
		}
	}
}

// trickyNames is one filename per way a shell could take a name apart, shared
// with the VM suite's guest fixture so both prove the same quoting.
func trickyNames() []string {
	return []string{
		"plain.txt",
		"spaced name.txt",
		"single'quote.txt",
		"dollar$sign.txt",
		"back`tick.txt",
		"new\nline.txt",
		"star*glob.txt",
	}
}

// A name is only tricky if it is: a guard against the list quietly losing its
// point to a rename.
func TestTrickyNamesCoverTheShellsSyntax(t *testing.T) {
	joined := strings.Join(trickyNames(), "")
	for _, want := range []string{" ", "'", "$", "`", "\n", "*"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no fixture name carries %q", want)
		}
	}
}

// requireGNUStat asserts the precondition the three tests above run on: a
// `stat` that takes `-c FORMAT`. That is GNU coreutils' spelling and BusyBox's
// — the two the guest command is written for — and it is not macOS's, whose
// BSD stat spells the same thing `-f`. Asserted rather than skipped, and
// asserted here rather than left to surface as an empty answer three tests
// later: a developer on a Mac should read why the suite wants coreutils, not
// puzzle over a filename that carries no time.
func requireGNUStat(t *testing.T) {
	t.Helper()

	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o600); err != nil {
		t.Fatalf("seeding the probe file: %v", err)
	}

	out, err := exec.CommandContext(t.Context(), "stat", "-c", "%Y", "--", probe).Output()
	if err != nil {
		t.Fatalf("`stat -c %%Y` failed (%v): these tests run the command the guest runs, "+
			"which needs a GNU coreutils or BusyBox stat — install coreutils "+
			"(macOS ships BSD stat, which spells the format -f)", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		t.Fatal("`stat -c %Y` answered nothing: these tests run the command the guest runs, " +
			"which needs a GNU coreutils or BusyBox stat")
	}
}
