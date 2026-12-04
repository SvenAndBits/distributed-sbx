package filedetails

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestSVGQualifiedRoot(t *testing.T) {
	for _, prefix := range []string{"s", "svg", strings.Repeat("namespace", 2*xmlScanBlockSize)} {
		for _, preamble := range []string{"", "<!--" + strings.Repeat("x", 600) + "--><?metadata " + strings.Repeat("x", 600) + "?>"} {
			s := preamble + "<" + prefix + `:svg xmlns:` + prefix + `="http://www.w3.org/2000/svg" width="3" height="2"/>`
			r := &countingReader{ReaderAt: bytes.NewReader([]byte(s))}
			d, err := Parse(r, int64(len(s)), "not-svg.txt", DefaultCapBytes)
			if err != nil || d.Kind != protocol.FileKindImage || d.Format != "svg" || d.Image == nil || d.Image.Width != 3 || d.Image.Height != 2 {
				t.Fatalf("qualified SVG with prefix length %d: %+v %v", len(prefix), d, err)
			}
			if r.maxRead > xmlScanBlockSize {
				t.Fatalf("root name read exceeds block size: %d", r.maxRead)
			}
		}
	}
}

func TestSVGQualifiedRootNamespaceValidation(t *testing.T) {
	for _, s := range []string{
		`<s:svg xmlns:s="https://example.com/not-svg" width="3" height="2"/>`,
		`<s:svg width="3" height="2"/>`,
		`<s:svg xmlns:other="http://www.w3.org/2000/svg" width="3" height="2"/>`,
		`<s:document xmlns:s="http://www.w3.org/2000/svg" width="3" height="2"/>`,
		`<s:svg:svg xmlns:s="http://www.w3.org/2000/svg" width="3" height="2"/>`,
	} {
		d, err := Parse(bytes.NewReader([]byte(s)), int64(len(s)), "image.svg", DefaultCapBytes)
		if err == nil && d.Kind != protocol.FileKindOther {
			t.Fatalf("accepted non-SVG namespace or name: %+v", d)
		}
	}
}
