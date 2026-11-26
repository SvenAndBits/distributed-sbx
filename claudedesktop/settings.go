package claudedesktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Claude Desktop's SSH host list: the sshConfigs array of
// ~/.claude/settings.json. The file belongs to Claude Code and Claude Desktop;
// the helper owns only the entries whose id starts with its hub prefix
// (IDL 0110). Everything else stays byte for byte: the helper splices its
// entries into the file's text rather than decoding and re-encoding it.

// settingsKey is the documented key of Claude Desktop's SSH hosts.
const settingsKey = "sshConfigs"

// Entry is one sshConfigs entry the helper writes. sshPort and
// sshIdentityFile are left out: the alias's ssh_config block says both.
type Entry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	SSHHost string `json:"sshHost"`
}

// ErrNoClaudeDir is a machine without ~/.claude; the helper does not create
// it.
var ErrNoClaudeDir = errors.New("~/.claude does not exist")

// ErrSettingsInvalid is a settings file the helper will not write: not a JSON
// object, or with an sshConfigs that is not an array.
var ErrSettingsInvalid = errors.New("settings file is not a JSON object with an sshConfigs array")

// ErrSettingsReadOnly is a settings file without its owner's write
// permission, which the helper will not replace.
var ErrSettingsReadOnly = errors.New("settings file must be writable by its owner for the helper to update it")

// settingsAttempts is how often a write is recomputed when the file changes
// between the read and the write.
const settingsAttempts = 3

// writeSettings makes the helper's entries in settings.json exactly entries
// (none removes them all), and reports whether it wrote. It writes only when
// the entries differ, atomically, with the file's mode. The new content is
// written and synced to a temporary file first; then the file is read again,
// and only when it still holds what the content was computed from is the
// temporary file renamed over it. A change in between starts over from the
// new content, so a concurrent edit is kept; the window left is the re-read
// and the rename. staged, when set, runs after the temporary file is written
// and before the re-read.
func writeSettings(paths Paths, prefix string, entries []Entry, staged func()) (bool, error) {
	if _, err := os.Stat(paths.ClaudeDir()); errors.Is(err, fs.ErrNotExist) {
		return false, ErrNoClaudeDir
	} else if err != nil {
		return false, fmt.Errorf("read %s: %w", paths.ClaudeDir(), err)
	}
	target, err := resolveLink(paths.Settings())
	if err != nil {
		return false, err
	}
	for range settingsAttempts {
		data, mode, err := readSettings(target)
		if err != nil {
			return false, err
		}
		if data == nil && len(entries) == 0 {
			return false, nil
		}
		base := data
		if base == nil {
			base = []byte("{}\n")
		}
		updated, changed, err := spliceEntries(base, prefix, entries)
		if err != nil {
			return false, fmt.Errorf("%s: %w", target, err)
		}
		if !changed {
			return false, nil
		}
		// Caller validation: an operator who removed the owner's write
		// permission froze the file; the rename would replace it anyway.
		if data != nil && mode&0o200 == 0 {
			return false, fmt.Errorf("%s: %w", target, ErrSettingsReadOnly)
		}
		temp, err := stageFile(target, updated, mode)
		if err != nil {
			return false, err
		}
		if staged != nil {
			staged()
		}
		again, _, err := readSettings(target)
		if err != nil {
			_ = os.Remove(temp) // the update stops; the staged content is discarded
			return false, err
		}
		if !bytes.Equal(again, data) || (again == nil) != (data == nil) {
			_ = os.Remove(temp) // computed from content the file no longer holds
			continue
		}
		if err := commitFile(temp, target); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, fmt.Errorf("%s changed during each of %d attempts to update it", target, settingsAttempts)
}

// readSettings reads the file and its mode; a missing file is nil and 0600.
func readSettings(path string) ([]byte, fs.FileMode, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o600, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", path, err)
	}
	return data, info.Mode().Perm(), nil
}

// readEntries lists the helper's entries in settings.json; a missing file or
// directory has none.
func readEntries(paths Paths, prefix string) ([]Entry, error) {
	data, err := os.ReadFile(paths.Settings())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", paths.Settings(), err)
	}
	object, err := scanObject(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", paths.Settings(), err)
	}
	elements, err := object.elements(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", paths.Settings(), err)
	}
	var owned []Entry
	for _, element := range elements {
		if entry, ok := ownedEntry(element, prefix); ok {
			owned = append(owned, entry)
		}
	}
	return owned, nil
}

// settingsObject is where the parts of the top-level object sit in the file.
type settingsObject struct {
	// open is the offset just after "{", close the offset of "}".
	open, close int
	// lastEnd is the end of the last member's value, or -1 for an empty
	// object.
	lastEnd int
	// indent is the whitespace before a member's key on its line: the
	// sshConfigs key's when present, else the first member's.
	indent string
	// multiline is whether members start on lines of their own.
	multiline bool
	// valueStart and valueEnd bound the sshConfigs value; found says it is
	// present.
	valueStart, valueEnd int
	found                bool
}

// scanObject finds the top-level members of a JSON object.
func scanObject(data []byte) (settingsObject, error) {
	if !json.Valid(data) {
		return settingsObject{}, ErrSettingsInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return settingsObject{}, ErrSettingsInvalid
	}
	object := settingsObject{open: int(decoder.InputOffset()), lastEnd: -1}
	first := true
	// before is the end of the previous member, or the "{": Decoder.More
	// skips the whitespace that follows it.
	before := object.open
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return settingsObject{}, ErrSettingsInvalid
		}
		key, _ := token.(string)
		keyStart := skip(data, before, " \t\r\n,")
		if keyStart >= len(data) || data[keyStart] != '"' {
			return settingsObject{}, ErrSettingsInvalid
		}
		afterKey := int(decoder.InputOffset())
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return settingsObject{}, ErrSettingsInvalid
		}
		valueEnd := int(decoder.InputOffset())
		if first || key == settingsKey {
			lineStart := bytes.LastIndexByte(data[before:keyStart], '\n')
			object.multiline = lineStart >= 0
			object.indent = ""
			if object.multiline {
				object.indent = string(data[before+lineStart+1 : keyStart])
			}
		}
		if key == settingsKey {
			object.found = true
			object.valueStart = skip(data, afterKey, " \t\r\n:")
			object.valueEnd = valueEnd
		}
		object.lastEnd = valueEnd
		before = valueEnd
		first = false
	}
	if _, err := decoder.Token(); err != nil {
		return settingsObject{}, ErrSettingsInvalid
	}
	object.close = int(decoder.InputOffset()) - 1
	if strings.TrimSpace(object.indent) != "" {
		object.indent = ""
	}
	// An empty object gets its first member on a line of its own.
	if object.lastEnd < 0 {
		object.multiline = true
		object.indent = "  "
	}
	return object, nil
}

// skip moves past any of the bytes in set.
func skip(data []byte, from int, set string) int {
	for from < len(data) && strings.IndexByte(set, data[from]) >= 0 {
		from++
	}
	return from
}

// elements are the raw sshConfigs elements, in order.
func (o settingsObject) elements(data []byte) ([]json.RawMessage, error) {
	if !o.found {
		return nil, nil
	}
	value := data[o.valueStart:o.valueEnd]
	// A null sshConfigs holds no host, so it reads as an empty array and
	// the helper's write replaces it with a real one; nothing is lost.
	if string(value) == "null" {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	token, err := decoder.Token()
	// Caller validation: an sshConfigs that is not an array is not the
	// documented setting, and replacing it would lose what it holds.
	if err != nil || token != json.Delim('[') {
		return nil, ErrSettingsInvalid
	}
	var elements []json.RawMessage
	for decoder.More() {
		var element json.RawMessage
		if err := decoder.Decode(&element); err != nil {
			return nil, ErrSettingsInvalid
		}
		elements = append(elements, element)
	}
	return elements, nil
}

// ownedEntry is an element whose id starts with prefix.
func ownedEntry(element json.RawMessage, prefix string) (Entry, bool) {
	var entry Entry
	if err := json.Unmarshal(element, &entry); err != nil || !strings.HasPrefix(entry.ID, prefix) {
		return Entry{}, false
	}
	return entry, true
}

// spliceEntries replaces the owned elements of sshConfigs with entries, at
// the position of the first owned one (or at the end), and keeps every other
// byte of the file. changed is false when the array already says the same.
func spliceEntries(data []byte, prefix string, entries []Entry) ([]byte, bool, error) {
	object, err := scanObject(data)
	if err != nil {
		return nil, false, err
	}
	elements, err := object.elements(data)
	if err != nil {
		return nil, false, err
	}
	unit := "  "
	if strings.HasPrefix(object.indent, "\t") {
		unit = "\t"
	}
	elementIndent := object.indent + unit
	nl := lineEnding(data)
	rendered := make([]string, 0, len(entries))
	for _, entry := range entries {
		text, err := encodeEntry(entry, object.multiline, elementIndent, unit)
		if err != nil {
			return nil, false, err
		}
		rendered = append(rendered, strings.ReplaceAll(text, "\n", nl))
	}
	var updated []string
	placed := false
	for _, element := range elements {
		if _, owned := ownedEntry(element, prefix); owned {
			if !placed {
				updated = append(updated, rendered...)
				placed = true
			}
			continue
		}
		updated = append(updated, string(element))
	}
	if !placed {
		// No entry of the helper's to remove and none to add: the array
		// stays as it is, a null included.
		if len(entries) == 0 {
			return data, false, nil
		}
		updated = append(updated, rendered...)
	}
	if !object.found && len(updated) == 0 {
		return data, false, nil
	}
	array := "[]"
	switch {
	case len(updated) == 0:
	case object.multiline:
		array = "[" + nl + elementIndent + strings.Join(updated, ","+nl+elementIndent) + nl + object.indent + "]"
	default:
		array = "[" + strings.Join(updated, ",") + "]"
	}
	if object.found {
		same, err := sameJSON(data[object.valueStart:object.valueEnd], []byte(array))
		if err != nil || same {
			return data, false, err
		}
	}
	var out bytes.Buffer
	switch {
	case object.found:
		out.Write(data[:object.valueStart])
		out.WriteString(array)
		out.Write(data[object.valueEnd:])
	case object.lastEnd < 0:
		// An empty object gets the member on a line of its own.
		out.Write(data[:object.open])
		out.WriteString(nl + object.indent + `"` + settingsKey + `": ` + array + nl)
		out.Write(data[object.close:])
	case object.multiline:
		out.Write(data[:object.lastEnd])
		out.WriteString("," + nl + object.indent + `"` + settingsKey + `": ` + array)
		out.Write(data[object.lastEnd:])
	default:
		out.Write(data[:object.lastEnd])
		out.WriteString(`,"` + settingsKey + `":` + array)
		out.Write(data[object.lastEnd:])
	}
	return out.Bytes(), true, nil
}

// lineEnding is the file's dominant line ending, so that the lines the
// helper adds match the operator's: CRLF when more lines end in it than in a
// bare LF.
func lineEnding(data []byte) string {
	crlf := bytes.Count(data, []byte("\r\n"))
	if crlf > bytes.Count(data, []byte("\n"))-crlf {
		return "\r\n"
	}
	return "\n"
}

// encodeEntry writes an entry as JSON, indented for its place in a
// multi-line array, without HTML escaping.
func encodeEntry(entry Entry, multiline bool, prefix, unit string) (string, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if multiline {
		encoder.SetIndent(prefix, unit)
	}
	if err := encoder.Encode(entry); err != nil {
		return "", fmt.Errorf("encode the sshConfigs entry %s: %w", entry.ID, err)
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// sameJSON is whether two JSON texts differ only in whitespace.
func sameJSON(a, b []byte) (bool, error) {
	var left, right bytes.Buffer
	if err := json.Compact(&left, a); err != nil {
		return false, fmt.Errorf("compact sshConfigs: %w", err)
	}
	if err := json.Compact(&right, b); err != nil {
		return false, fmt.Errorf("compact sshConfigs: %w", err)
	}
	return bytes.Equal(left.Bytes(), right.Bytes()), nil
}
