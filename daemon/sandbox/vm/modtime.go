package vm

import (
	"strconv"
	"strings"
	"time"
)

// modTimesCommand is the shell run that answers one guest directory's
// modification times: for each name the listing carries, the name, then
// whatever `stat -c %Y` writes for it, with a NUL after each.
//
// stat writes to stdout directly rather than through a command substitution,
// so an entry costs one process rather than two, and the newline stat leaves
// behind is trimmed by parseModTimes rather than by another guest process.
//
// `stat -c` rather than GNU's `--printf '%n\0'`: neither GNU's nor BusyBox's
// stat turns a `\0` in the format into a NUL, and the guest image may be
// either — so the shell does the framing, with the names single-quoted
// because the shell is otherwise a parser between us and the filenames.
func modTimesCommand(dir string, names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = shellQuote(name)
	}

	return "cd " + shellQuote(dir) + " && for n in " + strings.Join(quoted, " ") + "; do " +
		`printf '%s\0' "$n"; stat -c '%Y' -- "$n" 2>/dev/null; printf '\0'; done`
}

// parseModTimes reads modTimesCommand's output into name → modification time.
// The fields are NUL framed in pairs — the name the shell was given, then the
// seconds stat printed for it — so a name with a space or a newline in it is
// one field.
//
// The seconds field carries stat's own trailing newline, trimmed here. An
// entry stat could not answer for leaves that field empty and is left out
// rather than guessed at; so is a trailing name with no field behind it. The
// caller leaves those entries' times zero.
func parseModTimes(out string) map[string]time.Time {
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")

	times := make(map[string]time.Time, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		sec, err := strconv.ParseInt(strings.TrimSuffix(fields[i+1], "\n"), 10, 64)
		if err != nil {
			continue
		}
		times[fields[i]] = time.Unix(sec, 0).UTC()
	}

	return times
}

// shellQuote wraps one word for a POSIX shell so it arrives verbatim: single
// quotes, with any embedded single quote spliced through. Inside
// single quotes every other byte — spaces, newlines, globs — is literal.
func shellQuote(word string) string {
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}
