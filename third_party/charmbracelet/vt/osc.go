// Package vt provides a virtual terminal implementation.
// SKIP: Fix typecheck errors - function signature mismatches and undefined types
package vt

import (
	"bytes"
	"image/color"

	"github.com/charmbracelet/x/ansi"
)

// handleOsc handles an OSC escape sequence.
func (e *Emulator) handleOsc(cmd int, data []byte) {
	e.flushGrapheme() // Flush any pending grapheme before handling OSC sequences.
	if !e.handlers.handleOsc(cmd, data) {
		e.logf("unhandled sequence: OSC %q", data)
	}
}

func (e *Emulator) handleTitle(cmd int, data []byte) {
	parts := bytes.Split(data, []byte{';'})
	if len(parts) != 2 {
		// Invalid, ignore
		return
	}
	switch cmd {
	case 0: // Set window title and icon name
		name := string(parts[1])
		e.iconName, e.title = name, name
		if e.cb.Title != nil {
			e.cb.Title(name)
		}
		if e.cb.IconName != nil {
			e.cb.IconName(name)
		}
	case 1: // Set icon name
		name := string(parts[1])
		e.iconName = name
		if e.cb.IconName != nil {
			e.cb.IconName(name)
		}
	case 2: // Set window title
		name := string(parts[1])
		e.title = name
		if e.cb.Title != nil {
			e.cb.Title(name)
		}
	}
}

func (e *Emulator) handleDefaultColor(cmd int, data []byte) {
	if cmd != 10 && cmd != 11 && cmd != 12 &&
		cmd != 110 && cmd != 111 && cmd != 112 {
		// Invalid, ignore
		return
	}

	parts := bytes.Split(data, []byte{';'})
	if len(parts) == 0 {
		// Invalid, ignore
		return
	}

	set := func(cmd int, c color.Color) {
		switch cmd {
		case 10, 110: // Foreground color
			e.SetForegroundColor(c)
		case 11, 111: // Background color
			e.SetBackgroundColor(c)
		case 12, 112: // Cursor color
			e.SetCursorColor(c)
		}
	}

	// The resets — 110, 111, 112 — take no value, and anything written after one
	// is not a colour to set but noise to ignore. They are answered here rather
	// than falling into the walk below, whose arithmetic is about 10, 11 and 12.
	if cmd >= 110 || len(parts) == 1 {
		set(cmd, nil)

		return
	}

	// Local patch: one sequence can carry several values, and they walk the
	// three colours in order from whichever this one names — `OSC 10;?;?` asks
	// for the foreground and then the background. Upstream reads anything but a
	// single value as invalid and drops it, which leaves the program that asked
	// waiting on a terminal that will never speak.
	for i, part := range parts[1:] {
		asked := cmd + i
		if asked > 12 {
			break
		}

		spec := string(part)
		if spec == "?" {
			e.reportColor(asked, e.defaultColor(asked))

			continue
		}

		if c := ansi.XParseColor(spec); c != nil {
			set(asked, c)
		}
	}
}

// defaultColor is the colour a query for cmd is answered with.
func (e *Emulator) defaultColor(cmd int) color.Color {
	switch cmd {
	case 10:
		return e.ForegroundColor()
	case 11:
		return e.BackgroundColor()
	case 12:
		return e.CursorColor()
	}

	return nil
}

func (e *Emulator) handleWorkingDirectory(cmd int, data []byte) {
	if cmd != 7 {
		// Invalid, ignore
		return
	}

	// The data is the working directory path.
	parts := bytes.Split(data, []byte{';'})
	if len(parts) != 2 {
		// Invalid, ignore
		return
	}

	path := string(parts[1])
	e.cwd = path

	if e.cb.WorkingDirectory != nil {
		e.cb.WorkingDirectory(path)
	}
}

func (e *Emulator) handleHyperlink(cmd int, data []byte) {
	parts := bytes.Split(data, []byte{';'})
	if len(parts) != 3 || cmd != 8 {
		// Invalid, ignore
		return
	}

	e.scr.cur.Link.Params = string(parts[1])
	e.scr.cur.Link.URL = string(parts[2])
}
