package vm

import (
	"strconv"
	"strings"
	"time"
)

// modTimesArgs is the /bin/sh argument list that answers one guest
// directory's modification times: for each name the listing carries, the
// name, then whatever `stat -c %Y` writes for it, with a NUL after each.
//
// stat writes to stdout directly rather than through a command substitution,
// so an entry costs one process rather than two, and the newline stat leaves
// behind is trimmed by parseModTimes rather than by another guest process.
//
// `stat -c` rather than GNU's `--printf '%n\0'`: neither GNU's nor BusyBox's
// stat turns a `\0` in the format into a NUL, and the guest image may be
// either — so the shell does the framing.
//
// The directory and the names are positional parameters, never part of the
// script: the shell does not parse them, and no single argument grows with the
// listing. Linux caps one argument at 128 KiB; files.MaxEntries names of at
// most 255 bytes each stay far below the total argument limit.
func modTimesArgs(dir string, names []string) []string {
	return append([]string{
		"-c",
		`cd "$1" || exit; shift; for n in "$@"; do printf '%s\0' "$n"; stat -c '%Y' -- "$n" 2>/dev/null; printf '\0'; done`,
		"mod-times", dir,
	}, names...)
}

// parseModTimes reads the output of modTimesArgs into name → modification time.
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
