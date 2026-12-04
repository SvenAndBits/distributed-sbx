package pty

import (
	"fmt"
	"io"
	"sort"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// screen is the authoritative terminal state for one process.
//
// The daemon runs a full VT emulator over every byte the program produces, so
// it always knows what the screen looks like — not merely what bytes went past.
// That is what lets a client that was not connected at the time, or one that
// reconnects after its tab was closed, be handed the current screen instead of
// a blank terminal or a replay of megabytes of scrollback.
//
// screen is not safe for concurrent use. Process serialises every call under
// its own mutex, which is also what makes snapshot-then-subscribe atomic.
type screen struct {
	emu *vt.Emulator

	// cursorVisible tracks DECTCEM, which the emulator applies internally but
	// does not expose. A snapshot has to restore it or a program that hid its
	// cursor gets one back on reattach.
	cursorVisible bool

	// modes are the terminal modes the program has changed. The emulator applies
	// them but exposes only alternate-screen state; a fresh client needs the rest
	// too, especially mouse tracking and bracketed paste.
	ansiModes           map[int]bool
	decModes            map[int]bool
	altScreen           bool
	altScreenMode       int
	normalScreen        *vt.Emulator
	normalCursorVisible bool

	// title is what the program last called this terminal, through OSC 0 or
	// OSC 2 — the sequence every shell prompt uses to name a window.
	//
	// Kept here rather than handed to a callback the caller supplies, and that
	// is a locking decision rather than a stylistic one. This is written from
	// inside the emulator, which runs under the Process's mutex; a callback out
	// to the node from there would take the node's mutex while holding the
	// Process's, and the node takes them the other way round — it holds its own
	// across Quiet and Title. One of those orders has to go, and the one that
	// costs nothing is this: the title sits here, and whoever wants it asks.
	title string
}

const scrollbackRows = 10_000

// replies is what this terminal owes the program drawing on it: the answers
// the emulator generates to the questions a program asks — what terminal is
// this (DA1), where did the cursor end up (CPR), and the like.
//
// Reading them is not optional. The emulator produces a reply into a pipe as it
// parses the query, and a pipe nobody reads blocks the writer — so a process
// with no reader here does not merely leave the program waiting for an answer, it
// stops the emulator mid-parse and freezes the screen on whatever was drawn
// before the first question.
func (s *screen) replies() io.Reader { return s.emu }

// close ends the replies, so whoever is reading them stops.
//
// The pipe is closed rather than the emulator: the emulator's own Close flips a
// field that the reading goroutine reads on its way into every Read, with
// nothing ordering the two. Closing the write end ends the read through the
// pipe's own synchronisation, and a reply written after it is refused instead
// of waiting for a reader that has gone.
func (s *screen) close() {
	if pipe, ok := s.emu.InputPipe().(io.Closer); ok {
		_ = pipe.Close()
	}
}

// paint tells the emulator what this terminal is drawn in.
//
// Without this it answers a program out of the library's defaults — white on
// black, a palette nobody chose — and every one of those answers is wrong about
// the window the operator is actually looking at. The colours are the hub's,
// compiled into both sides from `protocol/terminal-palette.json`, so what the
// node says it draws on is what the hub draws.
func paint(emu *vt.Emulator) {
	palette := protocol.Palette()

	emu.SetDefaultForegroundColor(palette.Foreground)
	emu.SetDefaultBackgroundColor(palette.Background())
	emu.SetDefaultCursorColor(palette.Cursor)

	// Set as defaults rather than as values: a program is free to set a colour
	// of its own, and resetting it puts this palette back rather than a colour
	// out of a library.
	for i, c := range palette.ANSI {
		emu.SetDefaultIndexedColor(i, c)
	}

	// And the cursor the hub draws, which is a steady block until a program
	// asks for another. The emulator's own default blinks, and a terminal that
	// reports a blinking cursor to a program while the operator watches a still
	// one is the same class of lie as the colours above.
	emu.SetDefaultCursorStyle(vt.CursorBlock, false)
}

func newScreen(cols, rows uint16) *screen {
	s := &screen{
		emu:           vt.NewEmulator(int(cols), int(rows)),
		cursorVisible: true,
		ansiModes:     make(map[int]bool),
		decModes:      make(map[int]bool),
	}
	s.emu.SetScrollbackSize(scrollbackRows)
	paint(s.emu)

	s.emu.SetCallbacks(vt.Callbacks{
		CursorVisibility: func(visible bool) { s.cursorVisible = visible },
		Title:            func(title string) { s.title = title },
		EnableMode:       func(mode ansi.Mode) { s.setMode(mode, true) },
		DisableMode:      func(mode ansi.Mode) { s.setMode(mode, false) },
	})
	// Observe alternate-screen entry before the emulator switches buffers. The
	// inactive normal buffer is otherwise not exposed, but a receiver needs it
	// for the later 1049l that returns from the TUI to its shell.
	s.emu.RegisterCsiHandler(ansi.Command('?', 0, 'h'), func(params ansi.Params) bool {
		if !s.altScreen {
			cursorVisible := s.cursorVisible
			params.ForEach(-1, func(_ int, mode int, _ bool) {
				if mode == ansi.ModeTextCursorEnable.Mode() {
					cursorVisible = true
				}
				if alternateScreenMode(mode) {
					s.normalScreen = s.emu.CloneNormalScreen()
					s.normalCursorVisible = cursorVisible
				}
			})
		}
		return false
	})
	// Run before the emulator's own RIS handler, which is registered earlier
	// and therefore visited later. Clearing first lets its reset callbacks put
	// back exactly the defaults it recognizes without retaining newer modes.
	s.emu.RegisterEscHandler('c', func() bool {
		clear(s.ansiModes)
		clear(s.decModes)
		s.cursorVisible = true
		s.altScreen = false
		s.altScreenMode = 0
		s.normalScreen = nil
		return false
	})

	return s
}

func (s *screen) setMode(mode ansi.Mode, enabled bool) {
	var modes map[int]bool
	switch mode.(type) {
	case ansi.ANSIMode:
		modes = s.ansiModes
	case ansi.DECMode:
		modes = s.decModes
		// The pinned daemon emulator does not implement the legacy 47 alias, so
		// claiming it here would make the snapshot switch a buffer the
		// authoritative emulator never switched.
		if mode.Mode() == 47 {
			return
		}
		// 1048 saves or restores a cursor; it is an action, not persistent mode
		// state. The emulator does not expose the saved position, so replaying
		// the selector would save the receiver's reset cursor instead.
		if mode.Mode() == ansi.ModeSaveCursor.Mode() {
			return
		}
		if alternateScreenMode(mode.Mode()) {
			s.altScreen = enabled
			if enabled {
				s.altScreenMode = mode.Mode()
			} else {
				s.altScreenMode = 0
				s.normalScreen = nil
			}
			return
		}
		// xterm.js does not implement highlight tracking or the old UTF-8 and
		// urxvt encodings. Sending them cannot restore receiver state and can
		// only compete with the supported mode that follows them.
		if mode.Mode() == ansi.ModeMouseHighlight.Mode() ||
			mode.Mode() == ansi.ModeMouseExtUtf8.Mode() ||
			mode.Mode() == ansi.ModeMouseExtUrxvt.Mode() {
			return
		}
		if mouseProtocol(mode.Mode()) {
			clearMouseProtocols(modes)
			if enabled {
				modes[mode.Mode()] = true
			}
			return
		}
		if mouseEncoding(mode.Mode()) {
			clearMouseEncodings(modes)
			if enabled {
				modes[mode.Mode()] = true
			}
			return
		}
	default:
		return
	}

	modes[mode.Mode()] = enabled
}

func alternateScreenMode(mode int) bool {
	return mode == ansi.ModeAltScreen.Mode() || mode == ansi.ModeAltScreenSaveCursor.Mode()
}

func mouseProtocol(mode int) bool {
	switch mode {
	case ansi.ModeMouseX10.Mode(),
		ansi.ModeMouseNormal.Mode(),
		ansi.ModeMouseButtonEvent.Mode(),
		ansi.ModeMouseAnyEvent.Mode():
		return true
	default:
		return false
	}
}

func mouseEncoding(mode int) bool {
	switch mode {
	case ansi.ModeMouseExtSgr.Mode(),
		ansi.ModeMouseExtSgrPixel.Mode():
		return true
	default:
		return false
	}
}

func clearMouseProtocols(modes map[int]bool) {
	for mode := range modes {
		if mouseProtocol(mode) {
			delete(modes, mode)
		}
	}
}

func clearMouseEncodings(modes map[int]bool) {
	for mode := range modes {
		if mouseEncoding(mode) {
			delete(modes, mode)
		}
	}
}

// write feeds terminal output to the emulator.
func (s *screen) write(p []byte) {
	// The emulator consumes everything it is given; a parse error would be a
	// bug in the emulator, not something a caller can act on.
	_, _ = s.emu.Write(p)
}

// resize changes the emulated terminal's dimensions.
func (s *screen) resize(cols, rows uint16) {
	width, height := int(cols), int(rows)
	if s.altScreen {
		// Alternate-screen programs redraw after SIGWINCH. Preserve the inactive
		// shell grid, which has no program drawing into it while it is hidden.
		s.normalScreen.ResizeReflow(width, height)
		s.emu.ResizeReflow(width, height)
		return
	}
	s.emu.ResizeReflow(width, height)
}

// snapshot renders the current screen as ANSI that reproduces it when written
// into a fresh terminal.
//
// The normal buffer uses explicit index commands to rebuild its scrollback; the
// alternate grid uses absolute positioning. Neither relies on newlines, whose
// wrapping behavior could shift the reconstructed screen.
func (s *screen) snapshot() string {
	var b strings.Builder

	// A reconnect reuses its xterm instance, so begin from the terminal's
	// defaults rather than assuming a fresh receiver. A mode the process turned
	// off while the socket was away must not survive there just because the
	// current snapshot has no enabled mode to replace it with.
	b.WriteString(ansi.RIS)

	// Hide the cursor for the duration of the repaint so a client does not
	// render it skittering across the screen line by line.
	b.WriteString("\x1b[?25l")

	// A snapshot is the state of a terminal, not only its cells. opencode keeps
	// drawing on the alternate screen and expects mouse reports after a viewer
	// reconnects; without these, xterm draws into scrollback and consumes mouse
	// gestures itself. Restore modes before the cells so they land in the buffer
	// the process is still using.
	b.WriteString(snapshotModes(s.ansiModes, false))
	b.WriteString(snapshotModes(s.decModes, true))
	if s.altScreen {
		b.WriteString(paintScreenWithScrollback(s.normalScreen, s.normalCursorVisible, s.autoWrap()))
		b.WriteString(ansi.SetMode(ansi.DECMode(s.altScreenMode)))
		b.WriteString(paintScreen(s.emu, s.cursorVisible))
	} else {
		b.WriteString(paintScreenWithScrollback(s.emu, s.cursorVisible, s.autoWrap()))
	}

	return b.String()
}

// repaint renders the current grids without rebuilding scrollback. A live
// viewer already has that history; only the cells xterm cropped during resize
// need replacing.
func (s *screen) repaint() string {
	var b strings.Builder

	b.WriteString("\x1b[?25l")
	if s.altScreen {
		b.WriteString(ansi.ResetMode(ansi.DECMode(s.altScreenMode)))
		b.WriteString(paintScreen(s.normalScreen, s.normalCursorVisible))
		b.WriteString(ansi.SetMode(ansi.DECMode(s.altScreenMode)))
	}
	b.WriteString(paintScreen(s.emu, s.cursorVisible))

	return b.String()
}

func (s *screen) autoWrap() bool {
	enabled, changed := s.decModes[ansi.ModeAutoWrap.Mode()]
	return !changed || enabled
}

// paintScreenWithScrollback renders the normal buffer as one continuous set of
// lines. Writing the retained lines before the visible rows makes a receiving
// terminal scroll them into its own history, so detaching and reattaching does
// not turn a long-running shell into only its last screen.
func paintScreenWithScrollback(emu *vt.Emulator, cursorVisible, autoWrap bool) string {
	width, height := emu.Width(), emu.Height()

	var b strings.Builder
	b.WriteString("\x1b[0m\x1b[2J\x1b[H")
	// Retained lines keep the width they had when they scrolled away. Let a line
	// wider than the current terminal reflow rather than overwrite its last cell.
	// A line exactly as wide does not wrap until another printable character, so
	// the explicit index below still advances it by exactly one physical row.
	b.WriteString(ansi.SetMode(ansi.DECMode(ansi.ModeAutoWrap.Mode())))

	scrollback := emu.Scrollback()
	for y := range scrollback.Len() {
		b.WriteString(renderSnapshotLine(scrollback.Line(y)))
		b.WriteString("\r\x1bD")
	}

	line := make(uv.Line, width)
	for y := range height {
		copyLine(line, emu, y)
		b.WriteString(renderSnapshotLine(line))
		if y < height-1 {
			b.WriteString("\r\x1bD")
		}
	}

	if !autoWrap {
		b.WriteString(ansi.ResetMode(ansi.DECMode(ansi.ModeAutoWrap.Mode())))
	}
	b.WriteString(paintCursor(emu, cursorVisible))

	return b.String()
}

// paintScreen renders the active grid and cursor without changing modes or
// buffers. snapshot composes it once for a normal terminal and twice when an
// alternate-screen TUI has an inactive normal buffer to preserve as well.
func paintScreen(emu *vt.Emulator, cursorVisible bool) string {
	width, height := emu.Width(), emu.Height()

	var b strings.Builder

	// Reset the pen, then clear: clearing paints with the current background,
	// so the order matters.
	b.WriteString("\x1b[0m\x1b[2J")

	line := make(uv.Line, width)
	for y := range height {
		copyLine(line, emu, y)

		fmt.Fprintf(&b, "\x1b[%d;1H", y+1)
		b.WriteString(renderSnapshotLine(line))
	}

	b.WriteString(paintCursor(emu, cursorVisible))

	return b.String()
}

// Snapshot painting starts from a cleared grid. Omit unstyled trailing blanks
// explicitly: ultraviolet's Render now preserves them, inflating blank screens.
// Styled or linked blanks still carry terminal state and must be rendered.
func renderSnapshotLine(line uv.Line) string {
	end := len(line)
	for end > 0 && (line[end-1].Equal(&uv.EmptyCell) || line[end-1].IsZero()) {
		end--
	}
	return line[:end].Render()
}

func copyLine(line uv.Line, emu *vt.Emulator, y int) {
	for x := range line {
		if cell := emu.CellAt(x, y); cell != nil {
			line[x] = *cell
		} else {
			line[x] = uv.EmptyCell
		}
	}
}

func paintCursor(emu *vt.Emulator, cursorVisible bool) string {
	var b strings.Builder
	b.WriteString("\x1b[0m")

	pos := emu.CursorPosition()
	if emu.PendingWrap() {
		x := pos.X
		for x > 0 && emu.CellAt(x, pos.Y).Width == 0 {
			x--
		}
		fmt.Fprintf(&b, "\x1b[%d;%dH", pos.Y+1, x+1)
		b.WriteString(uv.Line{*emu.CellAt(x, pos.Y)}.Render())
	} else {
		fmt.Fprintf(&b, "\x1b[%d;%dH", pos.Y+1, pos.X+1)
	}

	if cursorVisible {
		b.WriteString("\x1b[?25h")
	} else {
		b.WriteString("\x1b[?25l")
	}

	return b.String()
}

func snapshotModes(changed map[int]bool, dec bool) string {
	modes := make([]int, 0, len(changed))
	for mode := range changed {
		// Cursor visibility is restored after painting, so it does not briefly
		// expose the cursor while the snapshot is being drawn.
		if dec && mode == ansi.ModeTextCursorEnable.Mode() {
			continue
		}
		modes = append(modes, mode)
	}
	sort.Ints(modes)

	var b strings.Builder
	for _, mode := range modes {
		setting := ansi.SetMode
		if !changed[mode] {
			setting = ansi.ResetMode
		}
		if dec {
			b.WriteString(setting(ansi.DECMode(mode)))
		} else {
			b.WriteString(setting(ansi.ANSIMode(mode)))
		}
	}
	return b.String()
}
