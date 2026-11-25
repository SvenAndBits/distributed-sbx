package protocol

import (
	"image/color"
	"testing"
)

// The palette is compiled in, so these are about the file in the tree: that it
// parses, that nothing is missing, and that a file which cannot be read is
// refused rather than half-applied. The colours themselves are pinned where
// they are used — `daemon/pty/answers_test.go` asserts the exact bytes a
// program is answered with.

func TestPaletteReadsTheFileInTheTree(t *testing.T) {
	palette := Palette()

	for name, got := range map[string]color.Color{
		"foreground":          palette.Foreground,
		"cursor":              palette.Cursor,
		"selectionBackground": palette.SelectionBackground,
		"backdrop.light":      palette.Backdrop.Light,
		"backdrop.dark":       palette.Backdrop.Dark,
	} {
		if got == nil {
			t.Errorf("%s is missing", name)
		}
	}

	for i, c := range palette.ANSI {
		if c == nil {
			t.Errorf("colour %d is missing", i)
		}
	}
}

func TestPaletteAnswersWithTheDarkBackdrop(t *testing.T) {
	// What a program is asking when it asks for the background is whether it is
	// drawing on something light or something dark. Both backdrops answer that
	// the same way; the node picks one and it is the deeper.
	palette := Palette()

	if palette.Background() != palette.Backdrop.Dark {
		t.Errorf("background is %v, want the dark backdrop %v", palette.Background(), palette.Backdrop.Dark)
	}
}

func TestPaletteRefusesAFileItCannotRead(t *testing.T) {
	for _, test := range []struct {
		name string
		file string
	}{
		{"not JSON", `{`},
		{"a colour in another spelling", `{"foreground":"rgb(1,2,3)"}`},
		{"a colour short of its digits", `{"foreground":"#fff"}`},
		{"fewer than sixteen", `{"foreground":"#000000","cursor":"#000000","selectionBackground":"#000000",
			"backdrop":{"light":"#000000","dark":"#000000"},"ansi":{"black":"#000000"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parsePalette([]byte(test.file)); err == nil {
				t.Error("read a file it should have refused")
			}
		})
	}
}

func TestPaletteReadsAColour(t *testing.T) {
	got, err := parseHex("#0b0b0a")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if want := (color.RGBA{R: 0x0b, G: 0x0b, B: 0x0a, A: 0xff}); got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}
