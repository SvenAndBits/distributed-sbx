package filedetails

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func pdfFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/text.pdf")
	if err != nil {
		t.Fatal(err)
	}
	// Preconditions: the fixture is a complete PDF whose cross-reference table
	// points at its objects and whose page content draws the expected text.
	m := regexp.MustCompile(`startxref\n(\d+)\n%%EOF\n$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("fixture has no trailing startxref")
	}
	xref, _ := strconv.Atoi(string(m[1]))
	if !bytes.HasPrefix(b[xref:], []byte("xref\n0 6\n0000000000 65535 f \n")) {
		t.Fatalf("startxref %d does not point at the cross-reference table", xref)
	}
	for i := 1; i <= 5; i++ {
		entry := b[xref+len("xref\n0 6\n")+20*i:][:20]
		offset, err := strconv.Atoi(string(entry[:10]))
		if err != nil || string(entry[10:]) != " 00000 n \n" {
			t.Fatalf("cross-reference entry %d: %q", i, entry)
		}
		if !bytes.HasPrefix(b[offset:], fmt.Appendf(nil, "%d 0 obj\n", i)) {
			t.Fatalf("cross-reference entry %d points at offset %d without object %d", i, offset, i)
		}
	}
	s := regexp.MustCompile(`(?s)<< /Length (\d+) >>\nstream\n(.*)endstream`).FindSubmatch(b)
	if s == nil {
		t.Fatal("fixture has no content stream")
	}
	if n, _ := strconv.Atoi(string(s[1])); n != len(s[2]) || !bytes.Contains(s[2], []byte("(Distributed PDF fixture) Tj")) {
		t.Fatalf("content stream: length %s, content %q", s[1], s[2])
	}
	return b
}

func TestPDFFixture(t *testing.T) {
	b := pdfFixture(t)
	want := protocol.FileDetails{Kind: protocol.FileKindDocument, Status: protocol.FileDetailsReady, Format: "pdf", MIMEType: "application/pdf"}
	for _, tt := range []struct {
		name      string
		size, cap int64
		reader    []byte
	}{
		{"within cap", int64(len(b)), DefaultCapBytes, b},
		{"over cap", int64(len(b)), 1, b},
		// The synthetic large file supplies only the sniff window: a PDF
		// needs no read beyond its header.
		{"large", DefaultCapBytes + 1, DefaultCapBytes, b[:sniffSize]},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := &countingReader{ReaderAt: bytes.NewReader(tt.reader)}
			d, err := Parse(r, tt.size, "misleading.txt", tt.cap)
			if err != nil {
				t.Fatal(err)
			}
			if d.Document == nil || d.Document.Version != "1.4" {
				t.Fatalf("document: %+v", d.Document)
			}
			d.Document = nil
			if d != want {
				t.Fatalf("details: %+v", d)
			}
			if r.read != int(sniffSize) {
				t.Fatalf("read %d bytes; want the %d-byte sniff window", r.read, sniffSize)
			}
		})
	}
}

func TestPDFHeaders(t *testing.T) {
	for s, version := range map[string]string{"%PDF-1.7\n": "1.7", "%PDF-2.0\r%": "2.0", "%PDF-1.10\t": "1.10"} {
		d, err := Parse(bytes.NewReader([]byte(s)), int64(len(s)), "", DefaultCapBytes)
		if err != nil || d.Kind != protocol.FileKindDocument || d.Document == nil || d.Document.Version != version {
			t.Fatalf("%q: %+v %v", s, d, err)
		}
	}
	for _, s := range []string{"%PDF-", "%PDF-\n", "%PDF-x.y\n", "%PDF-1\n", "%PDF-1.\n", "%PDF-.4\n", "%PDF-12.0\n", "%PDF-1.4.1\n"} {
		if d, err := Parse(bytes.NewReader([]byte(s)), int64(len(s)), "document.pdf", DefaultCapBytes); err == nil {
			t.Fatalf("%q: accepted malformed PDF header as %+v", s, d)
		}
	}
	for _, s := range []string{"%PD", "%PDF", "%PDX-1.4\n", "%PS-Adobe-3.0\n"} {
		d, err := Parse(bytes.NewReader([]byte(s)), int64(len(s)), "document.pdf", DefaultCapBytes)
		if err != nil || d.Kind != protocol.FileKindOther {
			t.Fatalf("%q: %+v %v", s, d, err)
		}
	}
}
