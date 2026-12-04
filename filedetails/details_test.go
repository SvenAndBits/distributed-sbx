package filedetails

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	_ "golang.org/x/image/tiff"
)

func TestImageFixtures(t *testing.T) {
	for _, tt := range []struct {
		name, format, model  string
		width, height, depth int
	}{
		{"rgb.png", "png", "RGB", 3, 2, 8},
		{"rgba.png", "png", "RGBA", 3, 2, 8},
		{"gray16.png", "png", "Gray", 3, 2, 16},
		{"indexed.png", "png", "Indexed", 3, 2, 1},
		{"rgb.jpg", "jpeg", "YCbCr", 3, 2, 8},
		{"exif.jpg", "jpeg", "YCbCr", 3, 2, 8},
		{"indexed.gif", "gif", "Indexed", 3, 2, 8},
		{"local-palette.gif", "gif", "Indexed", 3, 2, 8},
		{"rgb.bmp", "bmp", "RGB", 3, 2, 8},
		{"rgb.tiff", "tiff", "RGB", 3, 2, 8},
		{"gray-be.tiff", "tiff", "Gray", 1, 1, 8},
		{"exif.tiff", "tiff", "RGB", 3, 2, 8},
		{"lossless.webp", "webp", "RGBA", 150, 100, 8},
		{"lossy.webp", "webp", "YCbCr", 150, 100, 8},
		{"intrinsic.svg", "svg", "", 96, 48, 0},
		{"viewbox.svg", "svg", "", 30, 20, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("testdata", tt.name))
			if err != nil {
				t.Fatal(err)
			}
			// Preconditions: committed raster fixtures contain decodable pixel data,
			// not only a synthetic header accepted by a metadata reader.
			if tt.format != "svg" {
				if _, _, err := image.Decode(bytes.NewReader(b)); err != nil {
					t.Fatalf("invalid fixture: %v", err)
				}
			}
			d, err := Parse(bytes.NewReader(b), int64(len(b)), "misleading.txt", DefaultCapBytes)
			if err != nil {
				t.Fatal(err)
			}
			if d.Kind != protocol.FileKindImage || d.Status != protocol.FileDetailsReady || d.Format != tt.format || d.MIMEType == "" || d.Image == nil {
				t.Fatalf("details: %+v", d)
			}
			i := d.Image
			if i.Width != tt.width || i.Height != tt.height || i.ColorModel != tt.model || i.BitDepth != tt.depth {
				t.Fatalf("image: %+v; want %dx%d %s/%d", i, tt.width, tt.height, tt.model, tt.depth)
			}
			if tt.name == "exif.jpg" || tt.name == "exif.tiff" {
				e := i.EXIF
				if e == nil || e.Make != "Acme" || e.Model != "Camera" || e.Orientation != 6 || e.ISO != 200 || e.ExposureTime != 0.008 || e.FNumber != 2.8 || e.FocalLength != 50 || e.DateTime != "2026:11:09 12:00:00" || e.Latitude == nil || *e.Latitude != -12.5 || e.Longitude == nil || *e.Longitude != 45 {
					t.Fatalf("EXIF: %+v", e)
				}
			}
		})
	}
}

func TestUnknownAndInputValidation(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("hello"), []byte("<html><svg width=\"2\" height=\"3\"/></html>"), []byte("not SVG <svg/>")} {
		d, err := Parse(bytes.NewReader(b), int64(len(b)), "image.png", 1)
		if err != nil || d.Kind != protocol.FileKindOther || d.Status != protocol.FileDetailsReady {
			t.Fatalf("unknown content: %+v %v", d, err)
		}
	}
	for _, tt := range []struct{ size, cap int64 }{{-1, 1}, {0, 0}, {0, -1}} {
		if _, err := Parse(bytes.NewReader(nil), tt.size, "", tt.cap); err == nil {
			t.Fatal("accepted invalid input")
		}
	}
	if _, err := Parse(nil, 0, "", 1); err == nil {
		t.Fatal("accepted nil reader")
	}
}

func TestMalformedSupportedAudioDispatch(t *testing.T) {
	b := []byte("ID3\x04\x00\x00")
	if _, err := Parse(bytes.NewReader(b), int64(len(b)), "misleading.txt", DefaultCapBytes); err == nil {
		t.Fatal("accepted a truncated ID3 header as unsupported content")
	}
}

func TestSVGLongRootAndBOM(t *testing.T) {
	for _, s := range []string{"\ufeff<svg width=\"3\" height=\"2\"/>", `<?xml version="1.0"?><!-- image --><svg width="3" height="2" data-long="` + strings.Repeat("a", 1024) + `"/>`} {
		d, err := Parse(bytes.NewReader([]byte(s)), int64(len(s)), "", DefaultCapBytes)
		if err != nil || d.Image == nil || d.Image.Width != 3 || d.Image.Height != 2 {
			t.Fatalf("SVG: %+v %v", d, err)
		}
	}
}

func TestSVGLongPreamble(t *testing.T) {
	for _, preamble := range []string{
		`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">`,
		"<!--" + strings.Repeat("x", 600) + "-->",
		"<?metadata " + strings.Repeat("x", 600) + "?>",
		"<?xml version=\"1.0\"?><!--" + strings.Repeat("x", 2*int(MaxReadSize)) + "--><?metadata " + strings.Repeat("?", 600) + "?>",
	} {
		s := preamble + `<svg xmlns="http://www.w3.org/2000/svg" width="3" height="2"/>`
		r := &countingReader{ReaderAt: bytes.NewReader([]byte(s))}
		d, err := Parse(r, int64(len(s)), "misleading.txt", DefaultCapBytes)
		if err != nil || d.Image == nil || d.Image.Width != 3 || d.Image.Height != 2 {
			t.Fatalf("long preamble: %+v %v", d, err)
		}
		if r.read > len(s)+int(sniffSize)+xmlScanBlockSize {
			t.Fatalf("preamble was reread: %d bytes for %d-byte source", r.read, len(s))
		}
		if r.maxRead > xmlScanBlockSize {
			t.Fatalf("XML preamble read exceeds block size: %d", r.maxRead)
		}
	}
	for _, s := range []string{
		"<!--" + strings.Repeat("x", 600) + "--><document><svg/></document>",
		"<?metadata " + strings.Repeat("x", 600) + "?><document/>",
		"<!--" + strings.Repeat("x", 600),
		"<?metadata " + strings.Repeat("x", 600),
		"<!-- invalid -- comment --><svg width=\"3\" height=\"2\"/>",
		"<??><svg width=\"3\" height=\"2\"/>",
	} {
		d, err := Parse(bytes.NewReader([]byte(s)), int64(len(s)), "image.svg", DefaultCapBytes)
		if err != nil || d.Kind != protocol.FileKindOther {
			t.Fatalf("non-SVG or malformed preamble: %+v %v", d, err)
		}
	}
	plain := strings.Repeat("plain source text\n", int(MaxReadSize)/16)
	r := &countingReader{ReaderAt: bytes.NewReader([]byte(plain))}
	d, err := Parse(r, int64(len(plain)), "image.svg", DefaultCapBytes)
	if err != nil || d.Kind != protocol.FileKindOther || r.read != int(sniffSize) {
		t.Fatalf("source sniff: %+v %v read %d", d, err, r.read)
	}
}

type countingReader struct {
	io.ReaderAt
	read    int
	maxRead int
}

func (r *countingReader) ReadAt(p []byte, off int64) (int, error) {
	r.maxRead = max(r.maxRead, len(p))
	n, err := r.ReaderAt.ReadAt(p, off)
	r.read += n
	return n, err
}

func TestOverCapDoesNotReadPayload(t *testing.T) {
	b, err := os.ReadFile("testdata/rgb.png")
	if err != nil {
		t.Fatal(err)
	}
	r := &countingReader{ReaderAt: bytes.NewReader(b)}
	d, err := Parse(r, DefaultCapBytes+1, "", DefaultCapBytes)
	// The synthetic large file supplies a complete sniff window, but no payload.
	if err == nil {
		t.Fatal("short reader accepted")
	}
	padded := make([]byte, int(sniffSize))
	copy(padded, b)
	r = &countingReader{ReaderAt: bytes.NewReader(padded)}
	d, err = Parse(r, DefaultCapBytes+1, "", DefaultCapBytes)
	if err != nil || d.Status != protocol.FileDetailsOverCap || d.CapBytes != DefaultCapBytes || d.Image != nil || r.read != int(sniffSize) {
		t.Fatalf("over cap: %+v %v reads %d", d, err, r.read)
	}
}

func TestMalformedImages(t *testing.T) {
	for _, name := range []string{"rgb.png", "rgb.jpg", "indexed.gif", "rgb.bmp", "rgb.tiff", "lossless.webp"} {
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			b = b[:12]
			if _, err := Parse(bytes.NewReader(b), int64(len(b)), name, DefaultCapBytes); err == nil {
				t.Fatal("accepted truncated image")
			}
		})
	}
	for _, s := range []string{`<svg width="NaN" height="1"/>`, `<svg width="100%" height="50%"/>`, `<svg viewBox="0 0 -2 4"/>`} {
		if _, err := Parse(bytes.NewReader([]byte(s)), int64(len(s)), "", DefaultCapBytes); err == nil {
			t.Fatal("accepted invalid SVG dimensions")
		}
	}
}

func TestBoundedReader(t *testing.T) {
	r := bytes.NewReader([]byte("abcdef"))
	b, err := ReadBytes(r, 6, 2, 3)
	if err != nil || string(b) != "cde" {
		t.Fatalf("range: %q %v", b, err)
	}
	for _, tt := range []struct{ size, off, n int64 }{{-1, 0, 0}, {6, -1, 1}, {6, 0, -1}, {6, 5, 2}, {6, math.MaxInt64, 1}, {math.MaxInt64, math.MaxInt64 - 1, 4}, {MaxReadSize + 1, 0, MaxReadSize + 1}} {
		if _, err := ReadBytes(r, tt.size, tt.off, tt.n); err == nil {
			t.Fatalf("accepted range: %+v", tt)
		}
	}
	if _, err := ReadBytes(r, 10, 0, 10); err == nil {
		t.Fatal("accepted short source")
	}
	s, err := Section(r, 6, 1, 4)
	if err != nil {
		t.Fatal(err)
	}
	b, err = io.ReadAll(s)
	if err != nil || string(b) != "bcde" {
		t.Fatalf("section: %q %v", b, err)
	}
}

func TestEXIFBigEndianAndMalformedOffsets(t *testing.T) {
	b := make([]byte, 26)
	copy(b, "MM\x00\x2a")
	o := binary.BigEndian
	o.PutUint32(b[4:], 8)
	o.PutUint16(b[8:], 1)
	o.PutUint16(b[10:], 0x0112)
	o.PutUint16(b[12:], 3)
	o.PutUint32(b[14:], 1)
	o.PutUint16(b[18:], 8)
	d, err := ParseEXIF(bytes.NewReader(b), int64(len(b)))
	if err != nil || d == nil || d.Orientation != 8 {
		t.Fatalf("big endian: %+v %v", d, err)
	}
	o.PutUint16(b[10:], 0x010f)
	o.PutUint16(b[12:], 2)
	o.PutUint32(b[14:], 100)
	o.PutUint32(b[18:], math.MaxUint32)
	if _, err := ParseEXIF(bytes.NewReader(b), int64(len(b))); err == nil {
		t.Fatal("accepted EXIF offset outside source")
	}
}

func TestEXIFDuplicateTagsBeforePayloadReads(t *testing.T) {
	for _, directory := range []string{"primary", "exif", "gps"} {
		for _, count := range []int{2, 64, math.MaxUint16} {
			t.Run(fmt.Sprintf("%s/%d", directory, count), func(t *testing.T) {
				o := binary.LittleEndian
				offset := 8
				if directory != "primary" {
					offset += 18
				}
				payloadOffset := offset + 2 + count*12 + 4
				b := make([]byte, payloadOffset+int(MaxReadSize))
				copy(b, "II\x2a\x00")
				o.PutUint32(b[4:], 8)
				if directory != "primary" {
					o.PutUint16(b[8:], 1)
					tag := uint16(0x8769)
					if directory == "gps" {
						tag = 0x8825
					}
					o.PutUint16(b[10:], tag)
					o.PutUint16(b[12:], 4)
					o.PutUint32(b[14:], 1)
					o.PutUint32(b[18:], uint32(offset))
				}
				o.PutUint16(b[offset:], uint16(count))
				for i := 0; i < count; i++ {
					p := b[offset+2+i*12:]
					tag := uint16(0x010f)
					if directory == "gps" {
						tag = 1
					}
					o.PutUint16(p, tag)
					o.PutUint16(p[2:], 2)
					o.PutUint32(p[4:], uint32(MaxReadSize))
					o.PutUint32(p[8:], uint32(payloadOffset))
				}
				r := &countingReader{ReaderAt: bytes.NewReader(b)}
				_, err := ParseEXIF(r, int64(len(b)))
				if err == nil || !strings.Contains(err.Error(), "duplicate TIFF tag") {
					t.Fatalf("duplicate tags accepted: %v", err)
				}
				if r.read > payloadOffset {
					t.Fatalf("duplicate payload read: %d bytes, metadata ends at %d", r.read, payloadOffset)
				}
			})
		}
	}
}
