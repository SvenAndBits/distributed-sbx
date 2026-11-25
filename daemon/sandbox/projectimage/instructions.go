package projectimage

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

type dockerInstruction struct {
	text string
	line int
}

type dockerHeredoc struct {
	name      string
	stripTabs bool
}

// dockerfileInstructions shares instruction boundaries between alias discovery,
// host selection and diagnostics. Heredocs belong to RUN/COPY/ADD (also inside
// ONBUILD), never their JSON forms. Bodies are consumed in declaration order,
// with exact terminators except for <<-'s leading-tab removal, as in BuildKit.
// An uncertain or unterminated boundary stops discovery rather than treating
// possible body content as build instructions.
func dockerfileInstructions(dockerfile []byte) ([]dockerInstruction, *dockerInstruction) {
	escape := "\\"
	if dockerDirective(dockerfile, "escape") == "`" {
		escape = "`"
	}
	var instructions []dockerInstruction
	var pending []dockerHeredoc
	var header dockerInstruction
	var continued string
	continuing := false
	startLine := 0
	text := strings.TrimPrefix(string(dockerfile), "\ufeff")
	for index, raw := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if len(pending) != 0 {
			terminator := strings.TrimSuffix(raw, "\r")
			if pending[0].stripTabs {
				terminator = strings.TrimLeft(terminator, "\t")
			}
			if terminator == pending[0].name {
				pending = pending[1:]
			}
			continue
		}
		line := strings.TrimRight(raw, " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !continuing {
			startLine = index + 1
			line = strings.TrimLeftFunc(line, unicode.IsSpace)
		}
		if strings.HasSuffix(line, escape) && !strings.HasSuffix(line, escape+escape) {
			continued += strings.TrimSuffix(line, escape)
			continuing = true
			continue
		}
		header = dockerInstruction{text: continued + line, line: startLine}
		continued = ""
		continuing = false
		var understood bool
		pending, understood = instructionHeredocs(header.text)
		if !understood { // The caller's possible heredoc body has no proven boundary.
			return instructions, &header
		}
		instructions = append(instructions, header)
	}
	if len(pending) != 0 { // An unterminated on-disk heredoc cannot be scanned past.
		return instructions, &header
	}
	return instructions, nil
}

var heredocWord = regexp.MustCompile(`^[0-9]*<<(-?)([^<]*)$`)

func instructionHeredocs(line string) ([]dockerHeredoc, bool) {
	fields := strings.Fields(line)
	if strings.EqualFold(fields[0], "ONBUILD") {
		fields = fields[1:]
	}
	if len(fields) < 2 || !strings.Contains(line, "<<") {
		return nil, true
	}
	switch strings.ToUpper(fields[0]) {
	case "RUN", "COPY", "ADD":
	default:
		return nil, true
	}
	operands := fields[1:]
	for len(operands) > 0 && strings.HasPrefix(operands[0], "--") {
		operands = operands[1:]
	}
	if len(operands) > 0 && strings.HasPrefix(operands[0], "[") && json.Valid([]byte(strings.Join(operands, " "))) {
		return nil, true // The caller's JSON form contains literal strings, not heredocs.
	}
	words, ok := rawDockerWords(line)
	if !ok { // Unbalanced caller quoting makes potential heredoc boundaries uncertain.
		return nil, false
	}
	var docs []dockerHeredoc
	for _, word := range words {
		match := heredocWord.FindStringSubmatch(word)
		if match == nil {
			if strings.Contains(word, "<<") && strings.ContainsAny(word, "$`") && !strings.HasPrefix(word, "'") {
				return nil, false // The caller's expansion may itself produce a heredoc marker.
			}
			continue
		}
		name, ok := heredocName(match[2])
		if !ok {
			return nil, false
		}
		docs = append(docs, dockerHeredoc{name: name, stripTabs: match[1] == "-"})
	}
	return docs, true
}

// BuildKit finds heredocs in whitespace-separated words retaining quotes and
// escapes. In particular, "<<EOF" is a literal word, while <<"EOF" is a marker.
func rawDockerWords(line string) ([]string, bool) {
	var words []string
	start := 0
	var quote rune
	escaped := false
	for index, char := range line {
		switch {
		case escaped:
			escaped = false
		case char == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if char == quote {
				quote = 0
			}
		case char == '\'' || char == '"':
			quote = char
		case unicode.IsSpace(char):
			if start < index {
				words = append(words, line[start:index])
			}
			start = index + len(string(char))
		}
	}
	if start < len(line) {
		words = append(words, line[start:])
	}
	return words, quote == 0 && !escaped
}

// Delimiter quote removal supports single/double/mixed quoting and backslash
// escapes. Expansion-bearing delimiters are left to BuildKit rather than guessed.
func heredocName(word string) (string, bool) {
	if word == "" { // A caller's detached delimiter is outside this scanner's grammar.
		return "", false
	}
	var name strings.Builder
	var quote byte
	for index := 0; index < len(word); index++ {
		char := word[index]
		switch {
		case char == '\\' && quote != '\'':
			index++
			if index == len(word) {
				return "", false
			}
			if quote == '"' && !strings.ContainsRune("$`\"\\", rune(word[index])) {
				name.WriteByte('\\')
			}
			name.WriteByte(word[index])
		case quote != 0:
			switch {
			case char == quote:
				quote = 0
			case quote == '"' && (char == '$' || char == '`'):
				return "", false
			default:
				name.WriteByte(char)
			}
		case char == '\'' || char == '"':
			quote = char
		case char == '$' || char == '`':
			return "", false
		default:
			name.WriteByte(char)
		}
	}
	return name.String(), quote == 0
}
