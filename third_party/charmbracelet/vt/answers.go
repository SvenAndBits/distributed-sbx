package vt

import (
	"bytes"
	"fmt"
	"image/color"
	"io"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Local patch: the questions upstream leaves unanswered, and one it answers
// with a claim this terminal cannot keep.
//
// This emulator is the only terminal a program on the far end has. Every
// question it does not answer is a program waiting for a reply that will never
// come, or falling back to a guess about what it is drawing on — and the
// viewer, which is a window and not a terminal, must not answer in its place.
//
// What is answered here is what the hub's xterm answers, because that is the
// thing drawing the result: a palette entry (OSC 4) and its reset (OSC 104),
// the settings DECRQSS asks about, and the multi-value forms of OSC 10, 11 and
// 12, which upstream reads as invalid and drops.

// deviceAttributes is what this terminal says it is.
//
// A device attributes reply is a promise about what the operator's window can
// draw, and this window is the node's emulator with xterm.js painting the
// result. So the list is what the pair of them can do: a VT220's sequences,
// parsed here, and colour, drawn there.
//
// Upstream promises 132-column support and selective erase as well. Neither is
// in this stack — DECCOLM is not implemented in this package, and DECSCA is
// stubbed out, as `emulator_test.go` says where its cases are commented out —
// and a program that believes a promise nobody keeps draws a screen the
// operator cannot read.
//
// xterm.js answers this question `?1;2c`, a VT100 with an advanced video
// option, which is not a claim about what it can render: it renders colour and
// most of VT220 either way. Its reply is irrelevant here for a better reason
// anyway — the viewer is silenced, so this is the only answer a program gets.
var deviceAttributes = ansi.PrimaryDeviceAttributes(
	62, // VT220
	22, // ANSI colour
)

// conformance is the level DECSCL reports: the same VT220 claimed above, with
// 7-bit controls, which is what this terminal sends.
//
// xterm.js says 61 — a VT100 — for the same reason its device attributes do.
// Two answers about the same terminal have to agree with each other before they
// agree with anybody else, so this one follows the claim above.
const conformance = `62;1"p`

// registerAnswerHandlers registers the handlers for the questions above.
func (e *Emulator) registerAnswerHandlers() {
	// Registered after upstream's, and the last registered is the first tried,
	// so this is the answer that goes out.
	e.RegisterCsiHandler('c', func(params ansi.Params) bool {
		if n, _, _ := params.Param(0, 0); n != 0 {
			return false
		}

		io.WriteString(e.pw, deviceAttributes) //nolint:errcheck,gosec

		return true
	})

	e.RegisterOscHandler(4, func(data []byte) bool {
		e.handleIndexedColor(data)
		return true
	})

	e.RegisterOscHandler(104, func(data []byte) bool {
		e.handleIndexedColorReset(data)
		return true
	})

	e.RegisterDcsHandler(ansi.Command(0, '$', 'q'), func(_ ansi.Params, data []byte) bool {
		e.handleRequestSetting(data)
		return true
	})
}

// handleIndexedColor handles OSC 4 — set or report a palette entry.
//
// The payload is pairs: `4 ; index ; spec ; index ; spec …`, where a spec of `?`
// asks rather than sets. A pair that cannot be read is skipped rather than
// abandoning the rest, which is what xterm does with the same input.
func (e *Emulator) handleIndexedColor(data []byte) {
	parts := bytes.Split(data, []byte{';'})

	for i := 1; i+1 < len(parts); i += 2 {
		index, ok := paletteIndex(parts[i])
		if !ok {
			continue
		}

		spec := string(parts[i+1])
		if spec != "?" {
			if c := ansi.XParseColor(spec); c != nil {
				e.SetIndexedColor(index, c)
			}

			continue
		}

		xrgb := ansi.XRGBColor{Color: e.IndexedColor(index)}
		io.WriteString(e.pw, fmt.Sprintf("\x1b]4;%d;%s\x07", index, xrgb.String())) //nolint:errcheck,gosec
	}
}

// handleIndexedColorReset handles OSC 104 — put palette entries back.
//
// `104` on its own resets the whole palette; `104 ; 1 ; 2` resets those two. A
// reset entry is one the terminal answers for out of its defaults again, which
// for a node is the palette the hub was built with.
func (e *Emulator) handleIndexedColorReset(data []byte) {
	parts := bytes.Split(data, []byte{';'})

	if len(parts) == 1 {
		for i := range 256 {
			e.SetIndexedColor(i, nil)
		}

		return
	}

	for _, part := range parts[1:] {
		if index, ok := paletteIndex(part); ok {
			e.SetIndexedColor(index, nil)
		}
	}
}

// paletteIndex reads a palette index, which is written in digits and nothing
// else — `strconv` alone would take `+1` and a terminal would not.
func paletteIndex(field []byte) (int, bool) {
	for _, b := range field {
		if b < '0' || b > '9' {
			return 0, false
		}
	}

	index, err := strconv.Atoi(string(field))
	if err != nil || index > 255 {
		return 0, false
	}

	return index, true
}

// handleRequestSetting handles DECRQSS — "what is this setting now".
//
// Vim asks it at startup to find out what it may draw with. The reply names the
// setting back: `DCS 1 $ r … ST` for one this terminal knows, and `DCS 0 $ r ST`
// for one it does not, which is the answer that means "I am a terminal, and that
// is not a thing I have". Silence is the one reply a program cannot act on.
//
// The five below are the five settings xterm.js answers, so a program finds the
// same questions answered wherever it looks. What comes back is this terminal's
// own state rather than a copy of xterm's answers, and in two places that is
// visibly better: xterm replies to an SGR request with a hardcoded `0m` whatever
// the pen is holding, and reports a conformance level that disagrees with the
// device attributes above.
func (e *Emulator) handleRequestSetting(data []byte) {
	// Not trimmed: the space in ` q` is part of the name, and a setting with an
	// intermediate byte is a different setting from one without.
	switch setting := string(data); setting {
	case "m": // SGR — the pen the cursor is carrying.
		pen := e.scr.Cursor().Pen
		e.reportSetting(sgrParams(pen.String()) + "m")
	case " q": // DECSCUSR — the shape of the cursor, and whether it blinks.
		e.reportSetting(strconv.Itoa(cursorStyleParam(e.scr.Cursor())) + " q")
	case "r": // DECSTBM — the scrolling region, in rows, counting from one.
		region := e.scr.ScrollRegion()
		e.reportSetting(fmt.Sprintf("%d;%dr", region.Min.Y+1, region.Max.Y))
	case `"q`: // DECSCA — whether what is written now is protected from erasure.
		// Nothing is, and nothing can be: this terminal has no selective erase,
		// which is why it does not claim any in `deviceAttributes` either.
		e.reportSetting(`0"q`)
	case `"p`: // DECSCL — which terminal this is being, and how it sends control bytes.
		e.reportSetting(conformance)
	default:
		io.WriteString(e.pw, "\x1bP0$r\x1b\\") //nolint:errcheck,gosec
	}
}

// reportSetting writes the reply for a setting this terminal has.
func (e *Emulator) reportSetting(setting string) {
	io.WriteString(e.pw, "\x1bP1$r"+setting+"\x1b\\") //nolint:errcheck,gosec
}

// cursorStyleParam is the cursor as DECSCUSR numbers it: shape in pairs,
// blinking first.
func cursorStyleParam(cursor Cursor) int {
	shape := map[CursorStyle]int{CursorBlock: 1, CursorUnderline: 3, CursorBar: 5}[cursor.Style]
	if cursor.Steady {
		return shape + 1
	}

	return shape
}

// SetDefaultCursorStyle sets the shape of the cursor this terminal has when no
// program has asked for another, and what a reset puts back.
//
// Local patch. The zero cursor here is a blinking block and the hub draws a
// steady one, so without this the node would answer DECSCUSR with a cursor
// nobody is looking at — the first divergence between what the terminal says
// and what the window shows, and one that a program's `ESC c` would otherwise
// reintroduce halfway through a session.
func (e *Emulator) SetDefaultCursorStyle(style CursorStyle, blink bool) {
	e.defaultCursor.style, e.defaultCursor.blink = style, blink
	e.scrs[0].setCursorStyle(style, blink)
	e.scrs[1].setCursorStyle(style, blink)
}

// sgrParams strips `CSI` and the final `m` off an SGR sequence.
//
// A reset is written `CSI m` with the parameter left out, which is legal to
// send and useless to reply with: a program reading the answer is parsing
// parameters, and an empty one tells it nothing. It goes back as the `0` it
// means.
func sgrParams(sequence string) string {
	params := strings.TrimSuffix(strings.TrimPrefix(sequence, "\x1b["), "m")
	if params == "" {
		return "0"
	}

	return params
}

// reportColor writes the reply to a query for one of the three default colours.
func (e *Emulator) reportColor(cmd int, c color.Color) {
	xrgb := ansi.XRGBColor{Color: c}
	if xrgb.Color == nil {
		return
	}

	switch cmd {
	case 10:
		io.WriteString(e.pw, ansi.SetForegroundColor(xrgb.String())) //nolint:errcheck,gosec
	case 11:
		io.WriteString(e.pw, ansi.SetBackgroundColor(xrgb.String())) //nolint:errcheck,gosec
	case 12:
		io.WriteString(e.pw, ansi.SetCursorColor(xrgb.String())) //nolint:errcheck,gosec
	}
}
