package vt

import (
	"strings"
	"testing"
	"time"
)

// A combining mark belongs to the character before it, however that character
// arrived. The printable-ASCII path used to write its cell immediately, which
// left a following mark with nowhere to go: it became a zero-width cell of its
// own, and the next write or erase destroyed it.
func TestCombiningMarkJoinsPrecedingASCII(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  []string
	}{
		{"bare", "bcé", []string{"b", "c", "é"}},
		{"then erase", "bcé\x1b[K", []string{"b", "c", "é"}},
		{"then another character", "bcéx", []string{"b", "c", "é", "x"}},
		{"several in a row", "áb́c", []string{"á", "b́", "c"}},
		{"mark on a wide character", "世́x", []string{"世́", "", "x"}},
		{"emoji with a modifier", "\U0001f44b\U0001f3ffx", []string{"\U0001f44b\U0001f3ff", "", "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			term := newTestTerminal(t, 10, 1)
			if _, err := term.WriteString(tc.input); err != nil {
				t.Fatal(err)
			}
			for x, want := range tc.want {
				cell := term.CellAt(x, 0)
				if cell == nil {
					t.Fatalf("cell %d: nil", x)
				}
				if cell.Content != want {
					t.Errorf("cell %d: got %q, want %q", x, cell.Content, want)
				}
			}
		})
	}
}

// A character is held back until the next one arrives, so it has to be flushed
// when the write ends or a caller reading the screen would not see it.
func TestLastCharacterIsFlushedWhenTheWriteEnds(t *testing.T) {
	term := newTestTerminal(t, 10, 1)
	if _, err := term.WriteString("hi"); err != nil {
		t.Fatal(err)
	}
	for x, want := range []string{"h", "i"} {
		if cell := term.CellAt(x, 0); cell == nil || cell.Content != want {
			t.Errorf("cell %d: got %v, want %q", x, cell, want)
		}
	}
}

// A single shift applies to one character, and the character it applies to may
// be a cluster no charset has a mapping for. Taking the shift only when the
// mapping happens left it set, and it landed on the character after.
func TestSingleShiftDoesNotLeakPastACluster(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  []string
	}{
		// SS2, then a cluster, then a plain character. The cluster has no
		// mapping; the "b" must not be drawn from the shifted set.
		{"cluster then plain", "\x1b*0\x8eáb", []string{"á", "b"}},
		// The same shift with a mappable character, to show it still applies.
		{"plain then plain", "\x1b*0\x8eab", []string{"▒", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			term := newTestTerminal(t, 10, 1)
			if _, err := term.WriteString(tc.input); err != nil {
				t.Fatal(err)
			}
			for x, want := range tc.want {
				if cell := term.CellAt(x, 0); cell == nil || cell.Content != want {
					t.Errorf("cell %d: got %v, want %q", x, cell, want)
				}
			}
		})
	}
}

// A long run of combining marks must finish writing and remain one intact cell.
// The ten-second budget bounds this completion smoke test; it does not prove
// linear complexity or distinguish linear from quadratic implementations.
func TestLongClusterWriteCompletesWithinBudget(t *testing.T) {
	input := "a" + strings.Repeat("́", 32*1024)
	term := NewEmulator(80, 24)
	var n int
	var err error

	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		n, err = term.WriteString(input)
		done <- time.Since(start)
	}()

	select {
	case elapsed := <-done:
		t.Logf("%d bytes in %v", len(input), elapsed)
	case <-time.After(10 * time.Second):
		t.Fatalf("writing %d bytes of one cluster did not finish in 10s", len(input))
	}
	if err != nil {
		t.Fatal(err)
	}
	if n != len(input) {
		t.Errorf("wrote %d bytes, want %d", n, len(input))
	}
	cell := term.CellAt(0, 0)
	if cell == nil {
		t.Fatal("cell (0, 0): nil")
	}
	if cell.Content != input {
		t.Error("cell (0, 0) does not contain the complete cluster")
	}
	if cell.Width != 1 {
		t.Errorf("cell (0, 0): width %d, want 1", cell.Width)
	}
	if pos := term.CursorPosition(); pos.X != 1 || pos.Y != 0 {
		t.Errorf("cursor: got %v, want (1, 0)", pos)
	}
}
