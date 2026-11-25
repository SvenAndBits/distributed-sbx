package vt

import (
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

func TestResizeReflowKeepsChronologicalTailAndPendingWrap(t *testing.T) {
	emu := NewEmulator(8, 3)
	emu.SetScrollbackSize(10)
	_, _ = emu.Write([]byte("abcdefgh\x1b[2;1Hijklmnop\x1b[3;1Hqrstuvwx"))

	emu.ResizeReflow(4, 3)

	assertLines(t, emu.Scrollback().Lines(), []string{"abcd", "efgh", "ijkl"})
	assertScreen(t, emu, []string{"mnop", "qrst", "uvwx"})
	if got := emu.CursorPosition(); got.X != 3 || got.Y != 2 {
		t.Fatalf("cursor = %v, want (3,2)", got)
	}

	_, _ = emu.Write([]byte("Z"))
	assertLines(t, emu.Scrollback().Lines(), []string{"abcd", "efgh", "ijkl", "mnop"})
	assertScreen(t, emu, []string{"qrst", "uvwx", "Z"})
}

func TestResizeReflowDoesNotDisturbTheParser(t *testing.T) {
	emu := NewEmulator(8, 2)
	_, _ = emu.Write([]byte("\x1b[31"))

	emu.ResizeReflow(4, 2)
	_, _ = emu.Write([]byte("mR"))

	cell := emu.CellAt(0, 0)
	if cell.Content != "R" {
		t.Fatalf("cell content = %q, want R", cell.Content)
	}
	want := ansi.Red
	if cell.Style.Fg != want {
		t.Fatalf("cell foreground = %#v, want %#v", cell.Style.Fg, want)
	}
}

func TestResizeReflowMakesAnInsertionPointAtTheRightEdgePendingWrap(t *testing.T) {
	emu := NewEmulator(8, 3)
	_, _ = emu.Write([]byte("abcdef"))

	emu.ResizeReflow(3, 3)
	_, _ = emu.Write([]byte("Z"))

	assertScreen(t, emu, []string{"abc", "def", "Z"})
}

func TestResizeReflowKeepsNarrowedRowsWhenWidening(t *testing.T) {
	emu := NewEmulator(8, 3)
	_, _ = emu.Write([]byte("abcdefghi"))

	emu.ResizeReflow(4, 3)
	emu.ResizeReflow(8, 3)
	_, _ = emu.Write([]byte("Z"))

	assertScreen(t, emu, []string{"abcd", "efgh", "iZ"})
}

func TestResizeReflowPreservesTheInactiveNormalScreen(t *testing.T) {
	emu := NewEmulator(8, 3)
	_, _ = emu.Write([]byte("abcdefgh\x1b[?1049hALT"))

	emu.ResizeReflow(4, 3)
	_, _ = emu.Write([]byte("\x1b[?1049l"))

	assertScreen(t, emu, []string{"abcd", "efgh", ""})
	_, _ = emu.Write([]byte("Z"))
	assertScreen(t, emu, []string{"abcd", "efgh", "Z"})
}

func TestResizeReflowMapsACursorOnAWideCellContinuation(t *testing.T) {
	emu := NewEmulator(6, 2)
	_, _ = emu.Write([]byte("界\x1b[1;2H"))

	emu.ResizeReflow(3, 2)

	if got := emu.CursorPosition(); got.X != 1 || got.Y != 0 {
		t.Fatalf("cursor = %v, want (1,0)", got)
	}
	if cell := emu.CellAt(0, 0); cell.Content != "界" || cell.Width != 2 {
		t.Fatalf("wide cell = %#v, want intact 界", cell)
	}
}

func TestResizeReflowReportsOnlyTheActiveCursor(t *testing.T) {
	emu := NewEmulator(8, 3)
	_, _ = emu.Write([]byte("abcdefgh\x1b[?1049h\x1b[3;8H"))
	var moves [][2]uv.Position
	emu.SetCallbacks(Callbacks{CursorPosition: func(old, new uv.Position) {
		moves = append(moves, [2]uv.Position{old, new})
	}})

	emu.ResizeReflow(4, 2)

	want := [2]uv.Position{uv.Pos(7, 2), uv.Pos(3, 1)}
	if len(moves) != 1 || moves[0] != want {
		t.Fatalf("cursor moves = %v, want [%v]", moves, want)
	}
}

func TestCloneNormalScreenPreservesPendingWrap(t *testing.T) {
	emu := NewEmulator(4, 2)
	_, _ = emu.Write([]byte("abcd"))

	clone := emu.CloneNormalScreen()
	_, _ = clone.Write([]byte("Z"))

	assertScreen(t, clone, []string{"abcd", "Z"})
}

func TestCloneNormalScreenCopiesWideCellsIndependently(t *testing.T) {
	emu := NewEmulator(4, 2)
	_, _ = emu.Write([]byte("界"))

	clone := emu.CloneNormalScreen()
	emu.SetCell(0, 0, &uv.Cell{Content: "x", Width: 1})

	if cell := clone.CellAt(0, 0); cell.Content != "界" || cell.Width != 2 {
		t.Fatalf("cloned wide cell = %#v, want intact 界", cell)
	}
	if cell := clone.CellAt(1, 0); !cell.IsZero() {
		t.Fatalf("wide continuation = %#v, want a width-zero placeholder", cell)
	}
}

func TestFullResetClearsInactivePendingWrap(t *testing.T) {
	emu := NewEmulator(4, 2)
	_, _ = emu.Write([]byte("abcd\x1b[?1049h\x1bc\x1b[?1049lZ"))

	assertScreen(t, emu, []string{"Z", ""})
}

func assertLines(t *testing.T, got []uv.Line, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("line count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got := got[i].String(); got != want[i] {
			t.Errorf("line %d = %q, want %q", i, got, want[i])
		}
	}
}

func assertScreen(t *testing.T, emu *Emulator, want []string) {
	t.Helper()
	for y := range want {
		if got := emu.scr.buf.Line(y).String(); got != want[y] {
			t.Errorf("screen line %d = %q, want %q", y, got, want[y])
		}
	}
}
