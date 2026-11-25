package pty

import "github.com/charmbracelet/x/ansi/parser"

// The VT parser we emulate with treats bytes 0x80–0x9F as C1 control codes even
// while it is collecting the payload of a string sequence (OSC, DCS, SOS, PM,
// APC). In a UTF-8 terminal that is wrong: those bytes are continuation bytes,
// not controls.
//
// It bites immediately and visibly. Claude Code sets its window title with
//
//	ESC ] 0 ; ✳ Claude Code BEL
//
// and "✳" is E2 9C B3. The 9C is read as a String Terminator, so the sequence is
// dispatched early and the rest of the title — " Claude Code" — is printed onto
// row 0 of the screen. Every Claude Code session has a corrupted first line.
//
// xterm.js decodes UTF-8 before the state machine ever sees it and so does not
// have the problem, which means the two halves of the terminal disagree about
// what is on screen. The golden test in grid_test.go is what caught it.
//
// The correction is a single rule: inside a string sequence, 0x80–0xFF is data.
// A string still ends at ESC, BEL, CAN or SUB, which is what every harness
// actually emits — the C1 forms have not been usable in UTF-8 terminals for
// decades.
//
// This has to be done by amending the parser's shared transition table, because
// that table is a package-level value and nothing lets an emulator carry its
// own. Worth reporting upstream; drop this file once a released x/ansi handles
// UTF-8 in string sequences.
func init() {
	for _, state := range []parser.State{
		parser.OscStringState,
		parser.DcsStringState,
		parser.SosStringState,
		parser.PmStringState,
		parser.ApcStringState,
	} {
		parser.Table.AddRange(0x80, 0xFF, state, parser.PutAction, state)
	}
}
