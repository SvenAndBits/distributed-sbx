package setup

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The environment file is where a packaged daemon is configured, and it is what
// `setup` and `enroll` write.
//
// It is edited rather than generated. The file that ships is mostly comments —
// every setting with the paragraph explaining what it does and why it has no
// default — and an operator who runs `setup` on a machine they have already
// configured by hand should find their own notes still in it afterwards.
//
// So: a line that already sets one of the names being written is replaced where
// it stands, and a name that is not set anywhere is appended. Commented-out
// examples are left alone. They are documentation, not configuration, and
// uncommenting one in place would delete the sentence that says what the
// default is.
//
// One thing systemd's own parser does that this does not: a double-quoted value
// may run across several lines, and a line may be continued with a trailing
// backslash. Nothing either daemon reads is multi-line — every setting here is a
// path, an address, a duration or a comma-separated list — so this reads a file
// a line at a time, and a hand-written multi-line value would have its first
// line replaced and its continuation left behind. If a multi-line setting ever
// exists, this is where it has to be taught about them.

// changed is the header written above the settings this package appends, so an
// operator reading the file later can see which lines a command put there.
const changed = "# Written by `distributed setup`. Edit freely; it is read as-is."

// ReadEnv is the settings an environment file currently makes.
//
// A file that is not there is no settings rather than an error: a node that has
// never been configured is the ordinary case, and it is the one `setup` exists
// for.
func ReadEnv(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	values := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		name, value, ok := setting(scanner.Text())
		if ok {
			values[name] = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	return values, nil
}

// MergeEnv writes values into the environment file at path and leaves
// everything else in it exactly as it was.
//
// An empty value is a setting removed rather than one set to nothing: systemd
// reads `NAME=` as an empty string, and for every setting here that is a
// different thing from "unset" — an empty path is not the default path.
func MergeEnv(path string, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}

	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", path, err)
	}

	pending := map[string]string{}
	for name, value := range values {
		pending[name] = value
	}

	var out []string
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		line := scanner.Text()

		name, _, ok := setting(line)
		if !ok {
			out = append(out, line)

			continue
		}

		value, wanted := values[name]
		if !wanted {
			out = append(out, line)

			continue
		}

		// Every assignment of the name, not only the first. A file that sets one
		// twice is what hand-editing produces, and systemd takes the last — so
		// replacing the first and copying the second through verbatim would write
		// the new value, report it, and leave the daemon reading the old one.
		//
		// Replaced where it stands, so a setting keeps the comment above it that
		// explains what it is for. Deleted outright when the new value is empty,
		// and a repeat is deleted either way: one line now says what this is.
		if value != "" && pending[name] != "" {
			out = append(out, name+"="+quoted(value))
		}
		delete(pending, name)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	// Sorted, because a map is not ordered and a file that comes out in a
	// different order every run is a file nobody can diff.
	names := make([]string, 0, len(pending))
	for name, value := range pending {
		if value != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	if len(names) > 0 {
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
			out = append(out, "")
		}
		out = append(out, changed)
		for _, name := range names {
			out = append(out, name+"="+quoted(pending[name]))
		}
	}

	return writeEnv(path, strings.Join(out, "\n")+"\n")
}

// writeEnv replaces the file atomically, keeping the mode of the one that was
// there.
//
// A new file is world-readable: the daemon that reads it usually runs as another
// user — `distributed` under the system unit — and nothing in it is a secret.
// The enrollment credential is deliberately not here; it is in credentials.json,
// which is written 0600 by its owner.
func writeEnv(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	mode := fs.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}

	tmp, err := os.CreateTemp(dir, ".env-*")
	if err != nil {
		return fmt.Errorf("create a temporary file in %s: %w", dir, err)
	}
	// A file that was renamed is no longer here to remove, so this is only for
	// the paths that failed before the rename.
	defer os.Remove(tmp.Name()) //nolint:errcheck // see above

	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp.Name(), err)
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return fmt.Errorf("chmod %s: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}

	return nil
}

// setting reads one `NAME=value` line, and reports false for anything else — a
// comment, a blank line, or something an operator typed that is not a setting.
//
// A commented-out example is deliberately not a setting. It is the file's own
// documentation of what a name is for, and the whole shipped file is made of
// them.
func setting(line string) (name, value string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}

	name, value, found := strings.Cut(trimmed, "=")
	if !found {
		return "", "", false
	}

	// `export NAME=value` is not this format — systemd does not read it and
	// neither does docker's --env-file — but it is what a hand writes out of
	// shell habit, and treating the name as "export NAME" would leave the old
	// line in place while appending a new one below it, which systemd would then
	// ignore in favour of neither.
	name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "export "))
	if name == "" {
		return "", "", false
	}

	return name, unquote(strings.TrimSpace(value)), true
}

// unquote takes the quotes off a value that has a matching pair of them, the way
// systemd does when it reads one.
//
// Only the outer pair, and only when they match: this is not a shell, and a
// value that merely contains a quote is a value that contains a quote.
func unquote(value string) string {
	if len(value) < 2 {
		return unescape(value)
	}

	first, last := value[0], value[len(value)-1]
	if first != last || (first != '"' && first != '\'') {
		// Unquoted, and systemd still treats a backslash as an escape here — its
		// parser has a VALUE_ESCAPE state reached straight from VALUE. So a
		// hand-written `FOO=C:\work` reaches the daemon as `C:work`, and this
		// package has to read it the same way or the two disagree about a file
		// they are both looking at. Nothing this writes is ever in this shape:
		// `quoted` puts a backslash in quotes.
		return unescape(value)
	}

	inner := value[1 : len(value)-1]
	if first == '\'' {
		// Single quotes are literal, here as in a shell.
		return inner
	}

	// Inside double quotes a backslash escapes the next character, which is how a
	// value holding a quote of its own is written.
	return unescape(inner)
}

// unescape undoes one level of backslash escaping.
//
// In one pass rather than two chained replacements, because `\\"` is a literal
// backslash followed by the end of the value and not an escaped quote.
func unescape(value string) string {
	if !strings.Contains(value, `\`) {
		return value
	}

	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] == '\\' && i+1 < len(value) {
			i++
		}
		out.WriteByte(value[i])
	}

	return out.String()
}

// quoted is the value as it should be written.
//
// Quoted when it holds anything that would not survive being read back plainly —
// whitespace, a quote, the `#` that would otherwise be taken for a trailing
// comment, or a backslash. A project directory with a space in it is the case
// that made this worth doing rather than assuming.
//
// The backslash is the one that is easy to miss: systemd's env-file parser
// treats it as an escape *outside* quotes as well as inside, so a bare
// `FOO=C:\work` reaches the daemon as `C:work`. This package would have read its
// own file back as `C:\work` and been perfectly happy, which is the shape of bug
// where a round-trip test agrees with itself and the machine disagrees with both.
func quoted(value string) string {
	if !strings.ContainsAny(value, " \t\"'#\\") {
		return value
	}

	escaped := strings.ReplaceAll(value, `\`, `\\`)

	return `"` + strings.ReplaceAll(escaped, `"`, `\"`) + `"`
}
