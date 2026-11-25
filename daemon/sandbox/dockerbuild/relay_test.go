package dockerbuild

import (
	"slices"
	"strings"
	"testing"
)

// Build output reaches the dialog and the failure tail without terminal
// escape sequences: buildx colours its warning summary regardless of
// --progress plain, and the sequences are stripped line by line.
func TestRelayStripsEscapeSequences(t *testing.T) {
	t.Parallel()

	var lines []string
	tail := relay(strings.NewReader("#1 DONE\n\x1b[33m1 warning found\n\x1b[0m - InvalidDefaultArgInFrom\n"),
		func(line string) { lines = append(lines, line) })()
	want := []string{"#1 DONE", "1 warning found", " - InvalidDefaultArgInFrom"}
	if !slices.Equal(lines, want) {
		t.Fatalf("progress lines = %q, want %q", lines, want)
	}
	if tail != strings.Join(want, "\n") {
		t.Fatalf("tail = %q", tail)
	}
}

// A step that draws in place — a downloader's bar, a compiler's counter —
// redraws one line with carriage returns. The dialog shows lines, so what it
// gets is the frame the terminal would have been left with.
func TestRelayKeepsWhatACarriageReturnLeaves(t *testing.T) {
	t.Parallel()

	var lines []string
	relay(strings.NewReader("#8 12.3 25%\r50%\r100% done\n#8 DONE\n"),
		func(line string) { lines = append(lines, line) })()
	want := []string{"100% done", "#8 DONE"}
	if !slices.Equal(lines, want) {
		t.Fatalf("progress lines = %q, want %q", lines, want)
	}
}

// The control characters ansi.Strip writes through are not shown: a bell or a
// backspace in a dialog is noise at best.
func TestRelayDropsControlCharactersAndKeepsTabs(t *testing.T) {
	t.Parallel()

	var lines []string
	relay(strings.NewReader("#3 1.0\tbuilding\x07\x00 it\b\n"),
		func(line string) { lines = append(lines, line) })()
	want := []string{"#3 1.0\tbuilding it"}
	if !slices.Equal(lines, want) {
		t.Fatalf("progress lines = %q, want %q", lines, want)
	}
}

// One over-long line is the build's own output, not the end of it. The relay
// is the only reader of the child's pipe: a line it refuses to finish blocks
// the child on a full pipe until the deadline kills the build, and the
// operator is told the build was slow.
func TestRelayKeepsReadingPastAnOverlongLine(t *testing.T) {
	t.Parallel()

	blob := strings.Repeat("x", 3*maxLine)
	var lines []string
	tail := relay(strings.NewReader("#4 0.1 bundling\n"+blob+"\nERROR: step 4 failed\n"),
		func(line string) { lines = append(lines, line) })()

	if len(lines) != 3 {
		t.Fatalf("progress lines = %d, want the line before, the blob and the line after", len(lines))
	}
	if len(lines[1]) != maxLine {
		t.Fatalf("kept %d bytes of the long line, want %d", len(lines[1]), maxLine)
	}
	if !strings.HasSuffix(tail, "ERROR: step 4 failed") {
		t.Fatalf("tail = %q, want it to end with the failure", tail[max(0, len(tail)-40):])
	}
}

// The tail is the shape the build printed, blank lines included, and the
// newline the output ends with is not a line of its own.
func TestRelayKeepsBlankLinesAndDoesNotInventALastOne(t *testing.T) {
	t.Parallel()

	var lines []string
	relay(strings.NewReader("#1 DONE\n\n#2 DONE\n"), func(line string) { lines = append(lines, line) })()
	want := []string{"#1 DONE", "", "#2 DONE"}
	if !slices.Equal(lines, want) {
		t.Fatalf("progress lines = %q, want %q", lines, want)
	}
}

// A line cut at maxLine is cut on a byte, and a rune it lands inside would
// reach the dialog as a replacement character.
func TestRelayCutsALongLineWithoutBreakingARune(t *testing.T) {
	t.Parallel()

	// The multi-byte rune straddles the cut: the line is maxLine-1 bytes of
	// ASCII before it.
	var lines []string
	relay(strings.NewReader(strings.Repeat("x", maxLine-1)+"€ and the rest\n"),
		func(line string) { lines = append(lines, line) })()
	if len(lines) != 1 {
		t.Fatalf("progress lines = %d, want 1", len(lines))
	}
	if strings.ContainsRune(lines[0], '�') {
		t.Fatal("the cut left a replacement character in the line")
	}
	if len(lines[0]) != maxLine-1 {
		t.Fatalf("kept %d bytes, want the whole runes that fit in %d", len(lines[0]), maxLine)
	}
}
