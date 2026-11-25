package pty

import (
	"fmt"
	"image/color"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// Grid is a terminal screen reduced to the things two independent emulators can
// be expected to agree on: what each cell says, and how it is styled.
//
// It exists so the daemon's emulator can be diffed against xterm.js, which is
// the other half of the terminal — the daemon decides what the screen is, and
// the browser has to arrive at the same answer. hub/lib/grid.ts produces this
// same shape from an xterm.js buffer, and testdata/terminal holds the goldens
// the two are compared through.
type Grid struct {
	Cols  int    `json:"cols"`
	Rows  int    `json:"rows"`
	Lines []Line `json:"lines"`
}

// Line is one row: its text, plus the styling of any run of cells that is not
// simply default-on-default.
//
// Text is trimmed of trailing blanks, because a terminal cannot tell the
// difference between a space and an untouched cell and the two emulators fill
// them at different times.
type Line struct {
	Text string `json:"text"`
	Runs []Run  `json:"runs,omitempty"`
}

// Run is a stretch of cells sharing one style.
type Run struct {
	X   int    `json:"x"`
	Len int    `json:"len"`
	Fg  string `json:"fg,omitempty"`
	Bg  string `json:"bg,omitempty"`
	// Attrs is a stable subset of SGR attributes, one letter each: b bold,
	// d dim, i italic, u underline, r reverse, s strikethrough.
	Attrs string `json:"attrs,omitempty"`
}

// GridOf reduces an emulator's screen to a Grid.
func GridOf(emu *vt.Emulator) Grid {
	cols, rows := emu.Width(), emu.Height()
	grid := Grid{Cols: cols, Rows: rows, Lines: make([]Line, rows)}

	for y := range rows {
		var text strings.Builder
		var runs []Run

		for x := 0; x < cols; {
			cell := emu.CellAt(x, y)
			if cell == nil {
				x++
				continue
			}

			text.WriteString(cellText(cell))

			style := describe(cell)
			width := max(cell.Width, 1)

			// Merge with the previous run when the style is unchanged, so the
			// golden describes styling rather than cell boundaries.
			if n := len(runs); style != (Run{}) && n > 0 &&
				runs[n-1].X+runs[n-1].Len == x &&
				runs[n-1].Fg == style.Fg && runs[n-1].Bg == style.Bg &&
				runs[n-1].Attrs == style.Attrs {
				runs[n-1].Len += width
			} else if style != (Run{}) {
				style.X, style.Len = x, width
				runs = append(runs, style)
			}

			x += width
		}

		grid.Lines[y] = Line{Text: strings.TrimRight(text.String(), " "), Runs: runs}
	}

	return grid
}

// cellText is what a cell displays. An empty cell reads as a space: no terminal
// can distinguish an untouched cell from one holding a space.
func cellText(cell *uv.Cell) string {
	if cell.Content == "" {
		return " "
	}
	return cell.Content
}

// describe reduces a cell's style to the comparable subset. A default-styled
// cell describes as the zero Run, which is left out of the golden entirely.
func describe(cell *uv.Cell) Run {
	var attrs strings.Builder

	for _, a := range []struct {
		mask uint8
		char byte
	}{
		{uv.AttrBold, 'b'},
		{uv.AttrFaint, 'd'},
		{uv.AttrItalic, 'i'},
		{uv.AttrReverse, 'r'},
		{uv.AttrStrikethrough, 's'},
	} {
		if cell.Style.Attrs&a.mask != 0 {
			attrs.WriteByte(a.char)
		}
	}

	// Underline is a style byte where zero means none.
	if cell.Style.Underline != 0 {
		attrs.WriteByte('u')
	}

	return Run{
		Fg:    describeColor(cell.Style.Fg),
		Bg:    describeColor(cell.Style.Bg),
		Attrs: attrs.String(),
	}
}

// describeColor names a colour the same way hub/lib/grid.ts does: the default
// colour is the empty string, palette entries are their index, and anything
// else is its 24-bit value.
func describeColor(c color.Color) string {
	switch v := c.(type) {
	case nil:
		return ""
	case ansi.BasicColor:
		return fmt.Sprintf("idx:%d", uint8(v))
	case ansi.IndexedColor:
		return fmt.Sprintf("idx:%d", uint8(v))
	default:
		r, g, b, _ := c.RGBA()
		return fmt.Sprintf("rgb:%02x%02x%02x", uint8(r>>8), uint8(g>>8), uint8(b>>8))
	}
}
