package pty

import (
	"fmt"
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// The property that matters for a snapshot is a round trip: writing the
// snapshot into a fresh terminal must reproduce the screen it came from, cell
// for cell. These tests assert exactly that, against a second independent
// instance of the same emulator, for output that exercises the features a
// harness TUI actually uses.

const (
	testCols = 40
	testRows = 10
)

func TestRenderSnapshotLineOmitsOnlyUnstyledTrailingBlanks(t *testing.T) {
	styledBlank := uv.EmptyCell
	styledBlank.Style.Attrs = uv.AttrBold
	linkedBlank := uv.EmptyCell
	linkedBlank.Link.URL = "https://example.com"
	cases := []struct {
		name string
		line uv.Line
		want uv.Line
	}{
		{"blank", uv.NewLine(1000), nil},
		{"trailing blanks", uv.Line{{Content: "x", Width: 1}, uv.EmptyCell, uv.EmptyCell}, uv.Line{{Content: "x", Width: 1}}},
		{"interior blank", uv.Line{uv.EmptyCell, {Content: "x", Width: 1}, uv.EmptyCell}, uv.Line{uv.EmptyCell, {Content: "x", Width: 1}}},
		{"styled blank", uv.Line{styledBlank, uv.EmptyCell}, uv.Line{styledBlank}},
		{"linked blank", uv.Line{linkedBlank, uv.EmptyCell}, uv.Line{linkedBlank}},
		{"wide character", uv.Line{{Content: "語", Width: 2}, {}, uv.EmptyCell}, uv.Line{{Content: "語", Width: 2}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := renderSnapshotLine(tc.line), tc.want.Render(); got != want {
				t.Errorf("rendered line = %q, want %q", got, want)
			}
		})
	}
}

// replay writes output into a screen, snapshots it, replays the snapshot into a
// fresh emulator, and returns both for comparison.
func replay(t *testing.T, output string) (*screen, *vt.Emulator) {
	t.Helper()

	s := newScreen(testCols, testRows)
	s.write([]byte(output))

	fresh := vt.NewEmulator(testCols, testRows)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}

	return s, fresh
}

// diffGrids reports the first cell where two emulators disagree.
func diffGrids(t *testing.T, want, got interface {
	CellAt(x, y int) *uv.Cell
},
) {
	t.Helper()
	diffGridsAt(t, want, got, testCols, testRows)
}

func diffGridsAt(t *testing.T, want, got interface {
	CellAt(x, y int) *uv.Cell
}, cols, rows int,
) {
	t.Helper()

	for y := range rows {
		for x := range cols {
			a, b := want.CellAt(x, y), got.CellAt(x, y)
			switch {
			case a == nil && b == nil:
				continue
			case a == nil || b == nil:
				t.Fatalf("cell (%d,%d): one side is out of bounds: %v vs %v", x, y, a, b)
			case !a.Equal(b):
				t.Fatalf("cell (%d,%d): %#v != %#v", x, y, *a, *b)
			}
		}
	}
}

func assertRoundTrips(t *testing.T, output string) {
	t.Helper()

	s, fresh := replay(t, output)
	diffGrids(t, s.emu, fresh)

	if want, got := s.emu.CursorPosition(), fresh.CursorPosition(); want != got {
		t.Errorf("cursor position = %v, want %v", got, want)
	}
}

func TestSnapshotRoundTrips(t *testing.T) {
	tests := map[string]string{
		"plain text":     "hello world",
		"multiple lines": "one\r\ntwo\r\nthree",
		"colours":        "\x1b[31mred\x1b[0m and \x1b[42mgreen background\x1b[0m",
		"bold and underline": "\x1b[1mbold\x1b[0m \x1b[4munderline\x1b[0m " +
			"\x1b[1;4;35mboth and magenta\x1b[0m",
		"256 colour":         "\x1b[38;5;208morange\x1b[0m",
		"true colour":        "\x1b[38;2;12;34;56mrgb\x1b[0m",
		"absolute cursor":    "\x1b[5;10Hplaced",
		"erase":              "filler text\x1b[2J\x1b[Hafter clear",
		"erase to line end":  "abcdefghij\x1b[1;4Hx\x1b[K",
		"wide characters":    "日本語のテキスト",
		"combining marks":    "é and café",
		"scrolled past top":  strings.Repeat("line\r\n", testRows+5),
		"hidden cursor":      "\x1b[?25lhidden",
		"reverse video":      "\x1b[7mreversed\x1b[0m",
		"trailing blanks":    "text   \r\n   \r\n",
		"full width line":    strings.Repeat("x", testCols),
		"wrapped past width": strings.Repeat("y", testCols+7),
	}

	for name, output := range tests {
		t.Run(name, func(t *testing.T) {
			assertRoundTrips(t, output)
		})
	}
}

func TestSnapshotRoundTripsAFullScreenOfMixedContent(t *testing.T) {
	// A crude stand-in for a harness TUI: every row styled differently, drawing
	// characters, and a cursor parked mid-screen.
	var b strings.Builder

	for y := range testRows {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[38;5;%dm", y+1, 16+y*7)
		fmt.Fprintf(&b, "│ row %-2d %s", y, strings.Repeat("─", 10))
	}
	b.WriteString("\x1b[0m\x1b[4;12H")

	assertRoundTrips(t, b.String())
}

func TestSnapshotPreservesUpstreamGraphemesAndHyperlinks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		output  string
		content string
		link    uv.Link
	}{
		{"combining mark before erase", "é\x1b[K", "é", uv.Link{}},
		{"hyperlink", "\x1b]8;id=42;https://example.com/\x1b\\X\x1b]8;;\x1b\\", "X", uv.Link{URL: "https://example.com/", Params: "id=42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fresh := replay(t, tc.output)
			t.Cleanup(s.close)
			cell := s.emu.CellAt(0, 0)
			if cell == nil || cell.Content != tc.content || cell.Link != tc.link {
				t.Fatalf("source cell = %#v, want content %q and link %#v", cell, tc.content, tc.link)
			}
			diffGrids(t, s.emu, fresh)
		})
	}
}

func TestSnapshotRestoresScrollback(t *testing.T) {
	source, fresh := replay(t, strings.Repeat("line\r\n", testRows+15))

	if want, got := source.emu.ScrollbackLen(), fresh.ScrollbackLen(); got != want {
		t.Fatalf("scrollback lines = %d, want %d", got, want)
	}
	for y := range source.emu.ScrollbackLen() {
		for x := range testCols {
			want := source.emu.ScrollbackCellAt(x, y)
			got := fresh.ScrollbackCellAt(x, y)
			switch {
			case want == nil && got == nil:
				continue
			case want == nil || got == nil:
				t.Fatalf("scrollback cell (%d,%d): one side is empty: %v vs %v", x, y, want, got)
			case !want.Equal(got):
				t.Fatalf("scrollback cell (%d,%d): %#v != %#v", x, y, *want, *got)
			}
		}
	}
}

func TestSnapshotReflowsWideScrollbackAfterNarrowResize(t *testing.T) {
	s := newScreen(10, 3)
	s.write([]byte("abcdefghij\r\nsecond\r\nthird\r\nfourth"))
	s.resize(5, 3)

	fresh := vt.NewEmulator(5, 3)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}

	var history []string
	for y := range fresh.ScrollbackLen() {
		var line strings.Builder
		for x := range 5 {
			if cell := fresh.ScrollbackCellAt(x, y); cell != nil {
				line.WriteString(cell.Content)
			}
		}
		history = append(history, line.String())
	}
	if got := strings.Join(history, ""); !strings.Contains(got, "abcdefghij") {
		t.Fatalf("reflowed scrollback = %q, want the complete wide line", got)
	}
}

func TestNarrowResizePreservesTheVisibleGrid(t *testing.T) {
	s := newScreen(8, 3)
	s.write([]byte("abcdefgh\x1b[2;1Hijklmnop\x1b[3;1Hqrstuvwx"))
	s.resize(4, 3)

	wantHistory := []string{"abcd", "efgh", "ijkl"}
	for y, want := range wantHistory {
		if got := s.emu.Scrollback().Line(y).String(); got != want {
			t.Errorf("scrollback line %d = %q, want %q", y, got, want)
		}
	}
	wantGrid := []string{"mnop", "qrst", "uvwx"}
	for y, want := range wantGrid {
		var line strings.Builder
		for x := range s.emu.Width() {
			line.WriteString(s.emu.CellAt(x, y).Content)
		}
		if got := line.String(); got != want {
			t.Errorf("visible line %d = %q, want %q", y, got, want)
		}
	}

	s.write([]byte("Z"))
	if got := s.emu.Scrollback().Line(3).String(); got != "mnop" {
		t.Errorf("scrollback after continued output = %q, want %q", got, "mnop")
	}
	if got := s.emu.CellAt(0, 2).Content; got != "Z" {
		t.Errorf("continued output = %q, want %q", got, "Z")
	}
}

func TestSnapshotRestoresNormalScrollbackBehindAlternateScreen(t *testing.T) {
	source, fresh := replay(t, strings.Repeat("shell line\r\n", testRows+5)+"\x1b[?1049hTUI")

	if !fresh.IsAltScreen() {
		t.Fatal("snapshot did not restore the alternate screen")
	}
	if want, got := source.normalScreen.ScrollbackLen(), fresh.ScrollbackLen(); got != want {
		t.Fatalf("normal scrollback lines = %d, want %d", got, want)
	}
}

func TestSnapshotRestoresHiddenCursor(t *testing.T) {
	_, fresh := replay(t, "\x1b[?25lgone")

	// The emulator does not expose visibility directly, so observe it the same
	// way the screen does.
	visible := true
	probe := vt.NewEmulator(testCols, testRows)
	probe.SetCallbacks(vt.Callbacks{CursorVisibility: func(v bool) { visible = v }})

	s := newScreen(testCols, testRows)
	s.write([]byte("\x1b[?25lgone"))
	if _, err := probe.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay: %v", err)
	}

	if visible {
		t.Error("snapshot made a hidden cursor visible again")
	}

	diffGrids(t, s.emu, fresh)
}

func TestSnapshotRestoresTerminalModes(t *testing.T) {
	s := newScreen(testCols, testRows)
	// The modes a current opencode TUI relies on while it is running. They are
	// deliberately fed through the emulator rather than assigned in the test:
	// this proves the callback path sees what the process wrote.
	s.write([]byte("\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h" +
		"\x1b[?1004h\x1b[?2004hterminal modes"))

	modes := make(ansi.Modes)
	fresh := vt.NewEmulator(testCols, testRows)
	fresh.SetCallbacks(vt.Callbacks{EnableMode: func(mode ansi.Mode) {
		modes.Set(mode)
	}, DisableMode: func(mode ansi.Mode) {
		modes.Reset(mode)
	}})
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}

	if !fresh.IsAltScreen() {
		t.Error("snapshot left a TUI in the normal buffer")
	}
	for _, mode := range []ansi.Mode{
		ansi.ModeMouseAnyEvent,
		ansi.ModeMouseExtSgr,
		ansi.ModeFocusEvent,
		ansi.ModeBracketedPaste,
	} {
		if !modes.IsSet(mode) {
			t.Errorf("snapshot did not restore mode %d", mode.Mode())
		}
	}

	diffGrids(t, s.emu, fresh)
}

func TestSnapshotUsesEffectiveAlternateScreenState(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("\x1b[?1049h\x1b[?1049lback on normal"))

	fresh := vt.NewEmulator(testCols, testRows)
	if _, err := fresh.Write([]byte("\x1b[?1049hstale alternate screen")); err != nil {
		t.Fatalf("prepare receiver: %v", err)
	}
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}
	if fresh.IsAltScreen() {
		t.Error("snapshot left the receiver's stale alternate screen active")
	}
	if strings.Contains(s.snapshot(), "\x1b[?1049h") {
		t.Error("normal-screen snapshot enabled the alternate screen")
	}
}

func TestSnapshotDoesNotClaimUnsupportedAlternateScreenAlias(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("\x1b[?47hstill normal"))

	if strings.Contains(s.snapshot(), "\x1b[?47h") {
		t.Error("snapshot replayed unsupported alternate-screen selector 47")
	}
}

func TestSnapshotPreservesAltScreenWithoutSavingCursor(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("normal buffer\x1b[?1047h\x1b[Halternate buffer"))

	fresh := vt.NewEmulator(testCols, testRows)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}
	if !fresh.IsAltScreen() {
		t.Fatal("snapshot did not restore the active 1047 alternate screen")
	}
	diffGrids(t, s.emu, fresh)

	leave := []byte("\x1b[?1047l")
	s.write(leave)
	if _, err := fresh.Write(leave); err != nil {
		t.Fatalf("leave alternate screen: %v", err)
	}
	diffGrids(t, s.emu, fresh)
}

func TestSnapshotDoesNotReplayCursorSaveAsModeState(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("\x1b[4;8H\x1b[?1048h\x1b[1;1H"))

	if strings.Contains(s.snapshot(), "\x1b[?1048h") {
		t.Error("snapshot saved the receiver's reset cursor instead of the authoritative one")
	}
}

func TestSnapshotPreservesTheNormalScreenUnderAFullScreenProgram(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("shell prompt\x1b[9;39H\x1b[?1049h\x1b[Hfull-screen program"))
	s.resize(testCols-5, testRows-2)

	fresh := vt.NewEmulator(testCols-5, testRows-2)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}
	if !fresh.IsAltScreen() {
		t.Fatal("snapshot did not restore the active alternate screen")
	}

	// The next bytes are live output after the snapshot. Leaving the TUI must
	// uncover the shell buffer and cursor that existed before it started, not a
	// blank buffer created by hydrating only the active screen.
	leave := []byte("\x1b[?1049l")
	s.write(leave)
	if _, err := fresh.Write(leave); err != nil {
		t.Fatalf("leave alternate screen: %v", err)
	}

	diffGrids(t, s.emu, fresh)
	// xterm clamps both buffers on resize. The pinned daemon emulator clamps
	// only the active one, so its inactive cursor remains out of bounds; the
	// snapshot must give the browser the valid position the terminal dimensions
	// permit rather than reproducing that upstream defect.
	if want, got := uv.Pos(testCols-6, testRows-3), fresh.CursorPosition(); want != got {
		t.Errorf("cursor after leaving alternate screen = %v, want %v", got, want)
	}
}

func TestSnapshotPreservesPendingWrapBehindTheAlternateScreen(t *testing.T) {
	s := newScreen(8, 3)
	s.write([]byte("abcdefgh\x1b[?1049hTUI"))
	s.resize(4, 3)

	fresh := vt.NewEmulator(4, 3)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}
	leaveAndContinue := []byte("\x1b[?1049lZ")
	s.write(leaveAndContinue)
	if _, err := fresh.Write(leaveAndContinue); err != nil {
		t.Fatalf("continue after alternate screen: %v", err)
	}

	diffGridsAt(t, s.emu, fresh, 4, 3)
	if got := fresh.CellAt(0, 2).Content; got != "Z" {
		t.Errorf("continued output = %q, want %q", got, "Z")
	}
}

func TestSnapshotRestoresHiddenCursorAfterPaintingBothBuffers(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("shell\x1b[?1049h\x1b[?25lfull-screen program"))

	if !strings.HasSuffix(s.snapshot(), "\x1b[?25l") {
		t.Error("snapshot left the normal buffer's visible cursor state active")
	}
}

func TestSnapshotCapturesModesBeforeAlternateScreenInTheSameSequence(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("\x1b[?25l\x1b[?25;1049hfull-screen program"))

	fresh := vt.NewEmulator(testCols, testRows)
	visible := true
	fresh.SetCallbacks(vt.Callbacks{CursorVisibility: func(next bool) { visible = next }})
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}
	if _, err := fresh.Write([]byte("\x1b[?1049l")); err != nil {
		t.Fatalf("leave alternate screen: %v", err)
	}
	if !visible {
		t.Error("normal buffer kept the cursor state from before grouped DECSET")
	}
}

func TestSnapshotUsesEffectiveMouseModes(t *testing.T) {
	tests := map[string]struct {
		output string
		want   string
		stale  string
	}{
		"later protocol wins": {
			output: "\x1b[?1003h\x1b[?1000h",
			want:   "\x1b[?1000h",
			stale:  "\x1b[?1003h",
		},
		"reset disables protocol": {
			output: "\x1b[?1003h\x1b[?1000l",
			stale:  "\x1b[?1003h",
		},
		"later encoding wins": {
			output: "\x1b[?1006h\x1b[?1016h",
			want:   "\x1b[?1016h",
			stale:  "\x1b[?1006h",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			s := newScreen(testCols, testRows)
			s.write([]byte(test.output))
			snapshot := s.snapshot()

			if test.want != "" && !strings.Contains(snapshot, test.want) {
				t.Errorf("snapshot omitted effective mode %q", test.want)
			}
			if strings.Contains(snapshot, test.stale) {
				t.Errorf("snapshot retained superseded mode %q", test.stale)
			}
		})
	}
}

func TestFullResetClearsTrackedModes(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("\x1b[?25l\x1b[?2026h\x1b[4h\x1bcafter reset"))
	snapshot := s.snapshot()

	for _, stale := range []string{"\x1b[?2026h", "\x1b[4h"} {
		if strings.Contains(snapshot, stale) {
			t.Errorf("snapshot retained mode %q across RIS", stale)
		}
	}

	if !strings.HasPrefix(snapshot, ansi.RIS) {
		t.Error("snapshot did not reset a reused receiver before repainting")
	}
	if !strings.HasSuffix(snapshot, "\x1b[?25h") {
		t.Error("snapshot did not restore the cursor RIS made visible")
	}
}

func TestFullResetClearsSnapshotScrollback(t *testing.T) {
	s := newScreen(testCols, testRows)
	for i := 0; i <= testRows; i++ {
		s.write([]byte("old history\r\n"))
	}
	if s.emu.ScrollbackLen() == 0 {
		t.Fatal("expected scrollback before RIS")
	}

	s.write([]byte("\x1bcafter reset"))
	snapshot := s.snapshot()
	if strings.Contains(snapshot, "old history") {
		t.Fatal("snapshot retained scrollback across RIS")
	}

	fresh := vt.NewEmulator(testCols, testRows)
	if _, err := fresh.Write([]byte(snapshot)); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}
	if fresh.ScrollbackLen() != 0 {
		t.Errorf("replayed snapshot scrollback lines = %d, want 0", fresh.ScrollbackLen())
	}
	diffGrids(t, s.emu, fresh)
}

func TestFullResetLeavesTheAlternateScreen(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("normal\x1b[?1049halt\x1bcafter reset"))

	if s.emu.IsAltScreen() {
		t.Fatal("authoritative emulator stayed on alternate screen after RIS")
	}
	fresh := vt.NewEmulator(testCols, testRows)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay snapshot: %v", err)
	}
	if fresh.IsAltScreen() {
		t.Error("snapshot restored alternate screen after RIS")
	}
	diffGrids(t, s.emu, fresh)
}

func TestSnapshotLeavesDisabledModesDisabled(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("\x1b[?7l\x1b[?1000h\x1b[?1000lplain terminal"))
	snapshot := s.snapshot()

	if strings.Contains(snapshot, "\x1b[?1000h") {
		t.Error("snapshot restored a mouse mode the process disabled")
	}
	if !strings.Contains(snapshot, "\x1b[?7l") {
		t.Error("snapshot omitted autowrap reset")
	}
}

func TestSnapshotFollowsAResize(t *testing.T) {
	s := newScreen(testCols, testRows)
	s.write([]byte("before resize"))
	s.resize(20, 5)

	if got := s.emu.Width(); got != 20 {
		t.Errorf("width after resize = %d, want 20", got)
	}

	fresh := vt.NewEmulator(20, 5)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay: %v", err)
	}

	for y := range 5 {
		for x := range 20 {
			a, b := s.emu.CellAt(x, y), fresh.CellAt(x, y)
			if a != nil && b != nil && !a.Equal(b) {
				t.Fatalf("cell (%d,%d) after resize: %#v != %#v", x, y, *a, *b)
			}
		}
	}
}

func TestSnapshotOfAnUntouchedScreenIsBlank(t *testing.T) {
	s := newScreen(testCols, testRows)

	// Whatever it contains, it must not contain stray text — and replaying it
	// must leave a fresh emulator equally empty.
	fresh := vt.NewEmulator(testCols, testRows)
	if _, err := fresh.Write([]byte(s.snapshot())); err != nil {
		t.Fatalf("replay: %v", err)
	}

	diffGrids(t, s.emu, fresh)
}
