package filedetails

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func svgRoot(r io.Reader) (xml.StartElement, error) {
	d := xml.NewDecoder(r)
	for {
		t, err := d.Token()
		if err != nil {
			return xml.StartElement{}, fmt.Errorf("read SVG root: %w", err)
		}
		// Input validation: XML cannot contain non-whitespace text before its root.
		if text, ok := t.(xml.CharData); ok && len(bytes.TrimSpace(bytes.TrimPrefix(text, []byte{0xef, 0xbb, 0xbf}))) != 0 {
			return xml.StartElement{}, fmt.Errorf("text before XML root")
		}
		if root, ok := t.(xml.StartElement); ok {
			// Input validation: an SVG substring in an HTML or XML document is not SVG.
			if root.Name.Local != "svg" || (root.Name.Space != "" && root.Name.Space != "http://www.w3.org/2000/svg") {
				return xml.StartElement{}, fmt.Errorf("XML root is not SVG")
			}
			return root, nil
		}
	}
}

func mayBeXML(b []byte) bool {
	b = bytes.TrimLeft(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), " \t\r\n")
	return len(b) == 0 || b[0] == '<'
}

const xmlScanBlockSize = 4096

// svgOffset skips XML preamble tokens in fixed-size blocks, without asking the
// XML decoder to allocate a token spanning a large comment or processing instruction.
// Ordinary source files never reach this scan, and non-SVG roots stop it immediately.
func svgOffset(r io.ReaderAt, size int64) (int64, bool, error) {
	s := io.NewSectionReader(r, 0, size)
	b := bufio.NewReaderSize(s, xmlScanBlockSize)
	if prefix, _ := b.Peek(3); bytes.Equal(prefix, []byte{0xef, 0xbb, 0xbf}) {
		if _, err := b.Discard(3); err != nil {
			return 0, false, fmt.Errorf("read XML prefix: %w", err)
		}
	}
	for {
		prefix, err := b.Peek(1)
		if errors.Is(err, io.EOF) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, fmt.Errorf("read XML preamble: %w", err)
		}
		if bytes.ContainsRune([]byte(" \t\r\n"), rune(prefix[0])) {
			if _, err := b.ReadByte(); err != nil {
				return 0, false, fmt.Errorf("read XML whitespace: %w", err)
			}
			continue
		}
		prefix, err = b.Peek(5)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, false, fmt.Errorf("read XML root: %w", err)
		}
		var terminator string
		var skip int
		switch {
		case bytes.HasPrefix(prefix, []byte("<?")):
			skip, terminator = 2, "?>"
		case bytes.HasPrefix(prefix, []byte("<!--")):
			skip, terminator = 4, "-->"
		case bytes.HasPrefix(prefix, []byte("<!DOC")):
			prefix, err := b.Peek(10)
			if err != nil && !errors.Is(err, io.EOF) {
				return 0, false, fmt.Errorf("read XML declaration: %w", err)
			}
			if len(prefix) < 10 || string(prefix[:9]) != "<!DOCTYPE" || !bytes.ContainsRune([]byte(" \t\r\n"), rune(prefix[9])) {
				return 0, false, nil
			}
			if _, err := b.Discard(10); err != nil {
				return 0, false, fmt.Errorf("read XML declaration: %w", err)
			}
			valid, err := skipXMLDeclaration(b)
			if err != nil {
				return 0, false, err
			}
			if !valid {
				return 0, false, nil
			}
			continue
		default:
			offset, err := s.Seek(0, io.SeekCurrent)
			if err != nil {
				return 0, false, fmt.Errorf("locate SVG root: %w", err)
			}
			offset -= int64(b.Buffered())
			svg, err := scanSVGRootName(b)
			return offset, svg, err
		}
		if _, err := b.Discard(skip); err != nil {
			return 0, false, fmt.Errorf("read XML token: %w", err)
		}
		if terminator == "?>" {
			first, err := b.Peek(1)
			if errors.Is(err, io.EOF) {
				return 0, false, nil
			}
			if err != nil {
				return 0, false, fmt.Errorf("read XML processing instruction: %w", err)
			}
			// Format validation: processing instructions require a target name.
			c := first[0]
			validTarget := c == ':' || c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80
			if !validTarget {
				return 0, false, nil
			}
		}
		valid, err := skipXMLToken(b, terminator)
		if err != nil {
			return 0, false, err
		}
		if !valid {
			return 0, false, nil
		}
	}
}

// scanSVGRootName retains only a potential three-byte local name. Namespace
// prefixes can span any number of read blocks; parseSVG validates the complete
// qualified name and resolves its namespace with the XML decoder afterward.
func scanSVGRootName(b *bufio.Reader) (bool, error) {
	c, err := b.ReadByte()
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read XML root name: %w", err)
	}
	if c != '<' {
		return false, nil
	}
	var local [3]byte
	length := 0
	qualified := false
	for {
		c, err := b.ReadByte()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read XML root name: %w", err)
		}
		switch {
		case bytes.ContainsRune([]byte(" \t\r\n/>"), rune(c)):
			return length == len(local) && local == [3]byte{'s', 'v', 'g'}, nil
		case c == ':':
			// Format validation: a qualified XML name has one nonempty prefix.
			if qualified || length == 0 {
				return false, nil
			}
			qualified = true
			length = 0
		case c == '_' || c == '-' || c == '.' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80:
			if length < len(local) {
				local[length] = c
			}
			if length <= len(local) {
				length++
			}
		default:
			return false, nil
		}
	}
}

func skipXMLDeclaration(b *bufio.Reader) (bool, error) {
	var quote byte
	depth := 0
	for {
		c, err := b.ReadByte()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read XML declaration: %w", err)
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '[':
			depth++
		case ']':
			depth--
		case '>':
			if depth == 0 {
				return true, nil
			}
		}
		// Format validation: a DTD cannot close an unopened internal subset.
		if depth < 0 {
			return false, nil
		}
	}
}

func skipXMLToken(b *bufio.Reader, end string) (bool, error) {
	matched := 0
	for {
		c, err := b.ReadByte()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read XML preamble token: %w", err)
		}
		// Format validation: a double dash in an XML comment must close it.
		if end == "-->" && matched == 2 && c != '>' {
			return false, nil
		}
		switch c {
		case end[matched]:
			matched++
			if matched == len(end) {
				return true, nil
			}
		case end[0]:
			matched = 1
		default:
			matched = 0
		}
	}
}

func parseSVG(r io.ReaderAt, size int64) (*protocol.FileImageDetails, error) {
	s, err := Section(r, size, 0, min(size, MaxReadSize))
	if err != nil {
		return nil, err
	}
	root, err := svgRoot(s)
	if err != nil {
		return nil, err
	}
	var width, height float64
	var box []string
	for _, a := range root.Attr {
		switch a.Name.Local {
		case "width":
			width = svgLength(a.Value)
		case "height":
			height = svgLength(a.Value)
		case "viewBox":
			box = strings.Fields(strings.ReplaceAll(a.Value, ",", " "))
		}
	}
	if len(box) == 4 {
		bw, ew := strconv.ParseFloat(box[2], 64)
		bh, eh := strconv.ParseFloat(box[3], 64)
		// Input validation: a viewBox must have finite, positive dimensions.
		if ew == nil && eh == nil && validDimension(bw) && validDimension(bh) {
			switch {
			case width == 0 && height == 0:
				width, height = bw, bh
			case width == 0:
				width = height * bw / bh
			case height == 0:
				height = width * bh / bw
			}
		}
	}
	// Input validation: percent-only SVGs without a viewBox have no intrinsic size.
	if !validDimension(width) || !validDimension(height) {
		return nil, fmt.Errorf("SVG has no positive intrinsic dimensions")
	}
	return &protocol.FileImageDetails{Width: int(math.Ceil(width)), Height: int(math.Ceil(height))}, nil
}

func validDimension(n float64) bool { return n > 0 && n < math.MaxInt32 && !math.IsNaN(n) }

func svgLength(s string) float64 {
	s = strings.TrimSpace(s)
	factor := 1.0
	for _, unit := range []struct {
		suffix string
		scale  float64
	}{{"px", 1}, {"in", 96}, {"cm", 96 / 2.54}, {"mm", 96 / 25.4}, {"pt", 96.0 / 72}, {"pc", 16}} {
		if strings.HasSuffix(s, unit.suffix) {
			s = strings.TrimSuffix(s, unit.suffix)
			factor = unit.scale
			break
		}
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || !validDimension(n*factor) {
		return 0
	}
	return n * factor
}
