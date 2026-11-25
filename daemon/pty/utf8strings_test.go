package pty

import "testing"

// These are the cases the untouched parser gets wrong, and the ones it already
// got right and must keep getting right. See utf8strings.go for why.
func TestStringSequencesDoNotLeakOntoTheScreen(t *testing.T) {
	cases := []struct {
		name  string
		write string
		want  string
	}{
		{"claude code title", "\x1b]0;✳ Claude Code\x07visible", "visible"},
		{"non-ascii title, st terminated", "\x1b]0;✳ title\x1b\\visible", "visible"},
		{"ascii title", "\x1b]0;title\x07visible", "visible"},
		{"non-ascii in an apc string", "\x1b_✳ payload\x1b\\visible", "visible"},
		{"non-ascii in a dcs string", "\x1bPq✳ payload\x1b\\visible", "visible"},
		{"non-ascii in an sos string", "\x1bX✳ payload\x1b\\visible", "visible"},
		{"non-ascii in a pm string", "\x1b^✳ payload\x1b\\visible", "visible"},
		// The correction must not swallow the terminators that are actually
		// used, or everything after a title would vanish.
		{"empty title", "\x1b]0;\x07visible", "visible"},
		{"cancelled title", "\x1b]0;✳\x18visible", "visible"},
		{"substituted title", "\x1b]0;✳\x1avisible", "visible"},
		{"title then more output", "\x1b]2;✳\x07a\x1b]2;✳\x07b", "ab"},
		// And ordinary text still has to survive, C1-range bytes included.
		{"non-ascii on screen", "✳ hello", "✳ hello"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newScreen(40, 3)
			s.write([]byte(c.write))

			if got := GridOf(s.emu).Lines[0].Text; got != c.want {
				t.Errorf("line 0 = %q, want %q", got, c.want)
			}
		})
	}
}
