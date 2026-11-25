package pty

import (
	"io"
	"testing"
)

// What a program gets back when it asks this terminal about itself.
//
// The node's emulator is the only terminal a program has: the hub draws a copy
// of its screen and deliberately says nothing. So every question a program asks
// is answered here or nowhere, and these are the answers — including the three
// the upstream emulator did not give, which is what the local patch in
// `third_party/charmbracelet/vt/answers.go` is for.

// asked writes output into a fresh screen and returns everything the terminal
// said back.
//
// The replies go into a pipe, and a pipe nobody reads blocks the writer — the
// same fact the daemon's `answer` goroutine exists for — so the reader starts
// before the question is asked.
func asked(t *testing.T, output string) string {
	t.Helper()

	s := newScreen(testCols, testRows)

	said := make(chan string, 1)
	go func() {
		reply, err := io.ReadAll(s.replies())
		if err != nil {
			said <- ""

			return
		}

		said <- string(reply)
	}()

	s.write([]byte(output))
	s.close()

	return <-said
}

func TestAnswersColourQueries(t *testing.T) {
	for _, test := range []struct {
		name  string
		asks  string
		wants string
	}{
		// The colours are the hub's, from protocol/terminal-palette.json: the
		// answer is about the window the operator is looking at, not about a
		// library's idea of a default terminal.
		{"the background", "\x1b]11;?\x07", "\x1b]11;rgb:0b0b/0b0b/0a0a\x07"},
		{"the foreground", "\x1b]10;?\x07", "\x1b]10;rgb:dcdc/d9d9/cfcf\x07"},
		{"the cursor", "\x1b]12;?\x07", "\x1b]12;rgb:7f7f/b8b8/9696\x07"},
		{"a palette entry", "\x1b]4;1;?\x07", "\x1b]4;1;rgb:cfcf/7f7f/7070\x07"},
		// One sequence, several values, walking the three colours in order.
		{
			"the foreground and the background at once",
			"\x1b]10;?;?\x07",
			"\x1b]10;rgb:dcdc/d9d9/cfcf\x07\x1b]11;rgb:0b0b/0b0b/0a0a\x07",
		},
		{
			"the background and cursor at once",
			"\x1b]11;?;?\x07",
			"\x1b]11;rgb:0b0b/0b0b/0a0a\x07\x1b]12;rgb:7f7f/b8b8/9696\x07",
		},
		{
			"set all three colours at once",
			"\x1b]10;#ff0000;#00ff00;#0000ff\x07\x1b]10;?;?;?\x07",
			"\x1b]10;rgb:ffff/0000/0000\x07\x1b]11;rgb:0000/ffff/0000\x07\x1b]12;rgb:0000/0000/ffff\x07",
		},
		{
			"reset all three colours",
			"\x1b]10;#ff0000;#00ff00;#0000ff\x07\x1b]110\x07\x1b]111\x07\x1b]112\x07\x1b]10;?;?;?\x07",
			"\x1b]10;rgb:dcdc/d9d9/cfcf\x07\x1b]11;rgb:0b0b/0b0b/0a0a\x07\x1b]12;rgb:7f7f/b8b8/9696\x07",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := asked(t, test.asks); got != test.wants {
				t.Errorf("asked for %s\n got %q\nwant %q", test.name, got, test.wants)
			}
		})
	}
}

func TestAnswersASetPaletteEntryWithWhatWasSet(t *testing.T) {
	// The set half of the same sequence still sets, and the answer that follows
	// is the new colour rather than the palette's.
	got := asked(t, "\x1b]4;1;#00ff00\x07\x1b]4;1;?\x07")

	if want := "\x1b]4;1;rgb:0000/ffff/0000\x07"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAnswersRequestedSettings(t *testing.T) {
	// DECRQSS, which vim asks at startup to find out what it may draw with.
	//
	// The five here are the five settings xterm.js answers, so a program finds
	// the same questions answered wherever it looks. The answers are this
	// terminal's own state, which in two of them is better than xterm's: it
	// replies to an SGR request with a hardcoded `0m` whatever the pen holds,
	// and reports a conformance level that disagrees with its own device
	// attributes.
	for _, test := range []struct {
		name  string
		asks  string
		wants string
	}{
		{"the pen a fresh terminal is holding", "\x1bP$qm\x1b\\", "\x1bP1$r0m\x1b\\"},
		{"the pen after the program set one", "\x1b[1;31m\x1bP$qm\x1b\\", "\x1bP1$r1;31m\x1b\\"},
		{"the cursor, which is the one the hub draws", "\x1bP$q q\x1b\\", "\x1bP1$r2 q\x1b\\"},
		{"the scrolling region", "\x1bP$qr\x1b\\", "\x1bP1$r1;10r\x1b\\"},
		{"the region after the program set one", "\x1b[2;5r\x1bP$qr\x1b\\", "\x1bP1$r2;5r\x1b\\"},
		{"whether anything is protected from erasure", "\x1bP$q\"q\x1b\\", "\x1bP1$r0\"q\x1b\\"},
		{"which terminal it is being", "\x1bP$q\"p\x1b\\", "\x1bP1$r62;1\"p\x1b\\"},
		// A setting this terminal really does not have. Answered, and answered
		// "no": silence is the one reply a program cannot act on.
		{"a setting it does not have", "\x1bP$qz\x1b\\", "\x1bP0$r\x1b\\"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := asked(t, test.asks); got != test.wants {
				t.Errorf("asked for %s\n got %q\nwant %q", test.name, got, test.wants)
			}
		})
	}
}

func TestAnswersTheSameCursorAfterAReset(t *testing.T) {
	// A program that resets the terminal gets the terminal back, and this one
	// has a steady block — the cursor the hub draws. The emulator's own zero
	// value blinks, so without the default being restored the answer here would
	// describe a cursor nobody is looking at from the reset onwards.
	got := asked(t, "\x1bc\x1bP$q q\x1b\\")

	if want := "\x1bP1$r2 q\x1b\\"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAnswersResetsAPaletteEntry(t *testing.T) {
	// OSC 104 puts an entry back, and back means the hub's palette rather than
	// the library's: the reset is what the node was built with.
	got := asked(t, "\x1b]4;1;#00ff00\x07\x1b]104;1\x07\x1b]4;1;?\x07")

	if want := "\x1b]4;1;rgb:cfcf/7f7f/7070\x07"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAnswersResetsTheWholePalette(t *testing.T) {
	got := asked(t, "\x1b]4;1;#00ff00;0;#ffffff\x07\x1b]104\x07\x1b]4;1;?;0;?\x07")
	if want := "\x1b]4;1;rgb:cfcf/7f7f/7070\x07\x1b]4;0;rgb:1414/1414/1212\x07"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAnswersWhatItIs(t *testing.T) {
	// A device attributes reply is a promise about what the operator's window
	// can draw, and this pins the promise: a VT220's sequences, parsed by the
	// node, and colour, drawn by the hub. Upstream also claimed 132 columns and
	// selective erase, and this stack has neither — DECCOLM is unimplemented in
	// the emulator, DECSCA is stubbed out. Nothing else answers this;
	// `web/src/ui/answers.ts` keeps the viewer quiet, so what is here is the
	// whole of what a program is told.
	got := asked(t, "\x1b[c")

	if want := "\x1b[?62;22c"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
