package doctor

import (
	"io"
	"os"

	"golang.org/x/term"
)

// Each output stream decides for itself: a JSON run can still print its plan
// on a terminal's stderr, while redirected reports contain no escape codes.
type reportStyle struct {
	color bool
}

func styleFor(w io.Writer) reportStyle {
	file, ok := w.(*os.File)
	// The caller may be a pipe, a file, or an in-memory report consumer.
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return reportStyle{}
	}

	return reportStyle{color: os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"}
}

func (s reportStyle) paint(code, text string) string {
	if !s.color {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}
