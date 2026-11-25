package protocol

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"image/color"
	"strconv"
)

// The terminal's colours, compiled in.
//
// One palette, two readers: the node sets its emulator from it, so a program
// asking what colour this terminal draws on gets an answer that is true of the
// window the operator is looking at, and the hub draws xterm with it. Read at
// build time on both sides — `go:embed` here, a JSON import in the bundle — so
// there is no file on a machine to go stale and nothing to keep in sync but
// this one.
//
// It lives beside the wire types for the same reason they do: it is a thing the
// node and the hub have to agree on exactly, and the compiler is what makes
// them.
//
//go:embed terminal-palette.json
var paletteJSON []byte

// TerminalPalette is what a terminal is drawn in.
//
// The sixteen and the foreground are the same whatever theme the operator has
// chosen, deliberately: what is on the screen is a program picking colours out
// of this palette on another machine, and it has no idea a page has a theme.
// Only Backdrop moves, and only by a shade — the terminal is a dark well in
// both.
type TerminalPalette struct {
	Foreground          color.Color
	Cursor              color.Color
	SelectionBackground color.Color
	// Backdrop is what the hub paints behind the cells, light theme then dark.
	Backdrop struct{ Light, Dark color.Color }
	// ANSI is colours 0 through 15, in the order a program indexes them.
	ANSI [16]color.Color
}

// Background is the colour the node answers with when a program asks what this
// terminal draws on.
//
// The dark backdrop, because a program asking is asking whether it is drawing
// on light or dark, and both backdrops are the same answer to that question;
// the shade between them is the hub's business, not the program's.
func (p TerminalPalette) Background() color.Color { return p.Backdrop.Dark }

// ansiOrder is colours 0 through 15 by the names the file gives them.
var ansiOrder = [16]string{
	"black", "red", "green", "yellow", "blue", "magenta", "cyan", "white",
	"brightBlack", "brightRed", "brightGreen", "brightYellow",
	"brightBlue", "brightMagenta", "brightCyan", "brightWhite",
}

var terminalPalette = mustParsePalette(paletteJSON)

// Palette returns the colours every terminal here is drawn in.
func Palette() TerminalPalette { return terminalPalette }

func mustParsePalette(data []byte) TerminalPalette {
	palette, err := parsePalette(data)
	if err != nil {
		// The file is compiled in, so this cannot depend on a machine: it is
		// wrong in the tree or it is right everywhere.
		panic(fmt.Sprintf("protocol: terminal-palette.json: %v", err))
	}

	return palette
}

func parsePalette(data []byte) (TerminalPalette, error) {
	var raw struct {
		Foreground          string `json:"foreground"`
		Cursor              string `json:"cursor"`
		SelectionBackground string `json:"selectionBackground"`
		Backdrop            struct {
			Light string `json:"light"`
			Dark  string `json:"dark"`
		} `json:"backdrop"`
		ANSI map[string]string `json:"ansi"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return TerminalPalette{}, fmt.Errorf("read palette: %w", err)
	}

	var palette TerminalPalette
	for _, field := range []struct {
		name string
		from string
		into *color.Color
	}{
		{"foreground", raw.Foreground, &palette.Foreground},
		{"cursor", raw.Cursor, &palette.Cursor},
		{"selectionBackground", raw.SelectionBackground, &palette.SelectionBackground},
		{"backdrop.light", raw.Backdrop.Light, &palette.Backdrop.Light},
		{"backdrop.dark", raw.Backdrop.Dark, &palette.Backdrop.Dark},
	} {
		parsed, err := parseHex(field.from)
		if err != nil {
			return TerminalPalette{}, fmt.Errorf("%s: %w", field.name, err)
		}

		*field.into = parsed
	}

	if len(raw.ANSI) != len(ansiOrder) {
		return TerminalPalette{}, fmt.Errorf("ansi: %d colours, want %d", len(raw.ANSI), len(ansiOrder))
	}

	for i, name := range ansiOrder {
		hex, ok := raw.ANSI[name]
		if !ok {
			return TerminalPalette{}, fmt.Errorf("ansi: no %s", name)
		}

		parsed, err := parseHex(hex)
		if err != nil {
			return TerminalPalette{}, fmt.Errorf("ansi.%s: %w", name, err)
		}

		palette.ANSI[i] = parsed
	}

	return palette, nil
}

// parseHex reads `#rrggbb`, which is what the file is written in and all it is
// allowed to be written in: a palette with two spellings is a palette somebody
// eventually writes twice.
func parseHex(s string) (color.Color, error) {
	if len(s) != 7 || s[0] != '#' {
		return nil, fmt.Errorf("%q is not #rrggbb", s)
	}

	value, err := strconv.ParseUint(s[1:], 16, 32)
	if err != nil {
		return nil, fmt.Errorf("%q is not #rrggbb: %w", s, err)
	}

	return color.RGBA{
		R: uint8(value >> 16), //nolint:gosec // masked to a byte by the shift and the parse width
		G: uint8(value >> 8 & 0xff),
		B: uint8(value & 0xff),
		A: 0xff,
	}, nil
}
