package opencodeserver

import "bytes"

// MaskJSONC replaces JSONC comments and trailing commas with spaces, keeping
// every other byte at its offset, so encoding/json can parse OpenCode's
// configuration and callers can splice the original text by offset. An
// unterminated block comment is returned unmasked and fails to parse.
func MaskJSONC(input []byte) []byte {
	text := MaskJSONCComments(input)
	quoted, escaped := false, false
	for i, char := range text {
		if quoted {
			switch {
			case escaped:
				escaped = false
			case char == '\\':
				escaped = true
			case char == '"':
				quoted = false
			}
			continue
		}
		if char == '"' {
			quoted = true
			continue
		}
		if char != ',' {
			continue
		}
		for j := i + 1; j < len(text); j++ {
			if next := text[j]; next == ' ' || next == '\n' || next == '\r' || next == '\t' {
				continue
			}
			if text[j] == ']' || text[j] == '}' {
				text[i] = ' '
			}
			break
		}
	}
	return text
}

// MaskJSONCComments replaces only comments with spaces, keeping newlines and
// every other byte at its offset.
func MaskJSONCComments(input []byte) []byte {
	text := bytes.Clone(input)
	quoted, escaped := false, false
	for i := 0; i < len(text); i++ {
		if quoted {
			switch {
			case escaped:
				escaped = false
			case text[i] == '\\':
				escaped = true
			case text[i] == '"':
				quoted = false
			}
			continue
		}
		if text[i] == '"' {
			quoted = true
			continue
		}
		if text[i] != '/' || i+1 == len(text) {
			continue
		}
		switch text[i+1] {
		case '/':
			for ; i < len(text) && text[i] != '\n'; i++ {
				text[i] = ' '
			}
		case '*':
			text[i], text[i+1] = ' ', ' '
			for i += 2; i+1 < len(text) && (text[i] != '*' || text[i+1] != '/'); i++ {
				if text[i] != '\n' {
					text[i] = ' '
				}
			}
			if i+1 >= len(text) {
				return bytes.Clone(input)
			}
			text[i], text[i+1] = ' ', ' '
			i++
		}
	}
	return text
}
