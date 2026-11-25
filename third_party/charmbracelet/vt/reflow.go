package vt

import (
	"io"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// ResizeReflow resizes both terminal buffers while reflowing the normal
// screen. The alternate screen is only cropped because its program redraws in
// response to SIGWINCH. Width must be at least two columns so every terminal
// grapheme remains representable.
func (e *Emulator) ResizeReflow(width, height int) {
	oldCursor := e.scr.cur.Position
	if e.scr == &e.scrs[0] {
		e.atPhantom = reflowScreen(&e.scrs[0], width, height, e.atPhantom)
		e.phantom[0] = e.atPhantom
		e.phantom[1] = resizeScreen(&e.scrs[1], width, height, e.phantom[1])
	} else {
		e.phantom[0] = reflowScreen(&e.scrs[0], width, height, e.phantom[0])
		e.atPhantom = resizeScreen(&e.scrs[1], width, height, e.atPhantom)
		e.phantom[1] = e.atPhantom
	}

	e.tabstops = uv.DefaultTabStops(width)
	if newCursor := e.scr.cur.Position; e.cb.CursorPosition != nil && oldCursor != newCursor {
		e.cb.CursorPosition(oldCursor, newCursor)
	}
	if e.isModeSet(ansi.ModeInBandResize) {
		_, _ = io.WriteString(e.pw, ansi.InBandResize(e.Height(), e.Width(), 0, 0))
	}
}

func resizeScreen(screen *Screen, width, height int, phantom bool) bool {
	x, y := screen.CursorPosition()
	if phantom && x < width-1 {
		phantom = false
		x++
	}

	screen.Resize(width, height)
	screen.cur.X = min(max(x, 0), width-1)
	screen.cur.Y = min(max(y, 0), height-1)
	screen.saved.X = min(max(screen.saved.X, 0), width-1)
	screen.saved.Y = min(max(screen.saved.Y, 0), height-1)
	return phantom
}

type reflowPosition struct {
	x, y int
}

func reflowScreen(screen *Screen, width, height int, phantom bool) bool {
	if screen.Width() == width && screen.Height() == height {
		return phantom
	}

	oldWidth := screen.Width()
	cursor, saved := screen.cur, screen.saved
	bottom := max(cursor.Y, saved.Y) + 1
	for y := screen.Height() - 1; y >= bottom; y-- {
		if meaningfulEnd(screen.buf.Line(y)) > 0 {
			bottom = y + 1
			break
		}
	}

	lines := make([]uv.Line, 0, bottom)
	cursorPosition := reflowPosition{}
	savedPosition := reflowPosition{}
	cursorPhantom := false
	for y := range bottom {
		end := meaningfulEnd(screen.buf.Line(y))
		cursorAnchor, savedAnchor := -1, -1
		if y == cursor.Y {
			switch {
			case phantom:
				cursorAnchor = oldWidth
			case cursor.X <= end:
				cursorAnchor = cursor.X
			default:
				cursorPosition = reflowPosition{x: min(cursor.X, width-1), y: len(lines)}
			}
			end = max(end, cursorAnchor)
		}
		if y == saved.Y {
			if saved.X <= end {
				savedAnchor = saved.X
			} else {
				savedPosition = reflowPosition{x: min(saved.X, width-1), y: len(lines)}
			}
			end = max(end, savedAnchor)
		}

		line := uv.NewLine(width)
		x := 0
		for sourceX := 0; sourceX < end; {
			cell := screen.CellAt(sourceX, y)
			cellWidth := max(cell.Width, 1)
			if x+cellWidth > width {
				lines = append(lines, line)
				line = uv.NewLine(width)
				x = 0
			}
			if cursorAnchor >= sourceX && cursorAnchor < sourceX+cellWidth {
				cursorPosition = reflowPosition{x: x + cursorAnchor - sourceX, y: len(lines)}
			}
			if savedAnchor >= sourceX && savedAnchor < sourceX+cellWidth {
				savedPosition = reflowPosition{x: x + savedAnchor - sourceX, y: len(lines)}
			}
			line.Set(x, cell)
			x += cellWidth
			sourceX += cellWidth
		}

		if cursorAnchor == end {
			cursorPosition, cursorPhantom = positionAtLineEnd(x, len(lines), width)
		}
		if savedAnchor == end {
			savedPosition, _ = positionAtLineEnd(x, len(lines), width)
		}
		lines = append(lines, line)
	}

	overflow := max(0, len(lines)-height)
	for _, line := range lines[:overflow] {
		screen.scrollback.Push(line)
	}

	screen.buf = uv.NewRenderBuffer(width, height)
	for y, line := range lines[overflow:] {
		for x := range width {
			if cell := line.At(x); cell.Width != 0 {
				screen.buf.SetCell(x, y, cell)
			}
		}
	}
	screen.scroll = screen.buf.Bounds()

	cursorVisible := cursorPosition.y >= overflow
	cursor.Position = uv.Pos(cursorPosition.x, cursorPosition.y-overflow)
	saved.Position = uv.Pos(savedPosition.x, savedPosition.y-overflow)
	screen.cur = cursor
	screen.saved = saved
	screen.cur.X = min(max(screen.cur.X, 0), width-1)
	screen.cur.Y = min(max(screen.cur.Y, 0), height-1)
	screen.saved.X = min(max(screen.saved.X, 0), width-1)
	screen.saved.Y = min(max(screen.saved.Y, 0), height-1)

	return cursorPhantom && cursorVisible
}

// PendingWrap reports whether the next printable character will wrap first.
func (e *Emulator) PendingWrap() bool {
	return e.atPhantom
}

// CloneNormalScreen copies the normal buffer into an independent emulator.
func (e *Emulator) CloneNormalScreen() *Emulator {
	source := &e.scrs[0]
	clone := NewEmulator(source.Width(), source.Height())
	clone.SetScrollbackSize(source.scrollback.MaxLines())
	for _, line := range source.scrollback.Lines() {
		clone.scrs[0].scrollback.Push(line)
	}
	for y := range source.Height() {
		for x := range source.Width() {
			if cell := source.CellAt(x, y); cell.Width != 0 {
				clone.scrs[0].SetCell(x, y, cell)
			}
		}
	}
	clone.scrs[0].cur = source.cur
	clone.scrs[0].saved = source.saved
	clone.atPhantom = e.phantom[0]
	if e.scr == source {
		clone.atPhantom = e.atPhantom
	}
	clone.phantom[0] = clone.atPhantom
	return clone
}

func meaningfulEnd(line uv.Line) int {
	for x := len(line) - 1; x >= 0; x-- {
		cell := line.At(x)
		if !cell.IsZero() && !cell.Equal(&uv.EmptyCell) {
			return x + max(cell.Width, 1)
		}
	}
	return 0
}

func positionAtLineEnd(x, y, width int) (reflowPosition, bool) {
	if x == width {
		return reflowPosition{x: width - 1, y: y}, true
	}
	return reflowPosition{x: x, y: y}, false
}
