package filedetails

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/ulikunitz/xz/lzma"
)

func TestArchiveFormats(t *testing.T) {
	for _, format := range []string{"zip", "tar", "tar.gz", "rar4", "rar5"} {
		t.Run(format, func(t *testing.T) {
			data := archiveFixture(t, format, 5)
			parseFormat := format
			if strings.HasPrefix(format, "rar") {
				parseFormat = "rar"
			}
			d, err := parseArchive(bytes.NewReader(data), int64(len(data)), parseFormat, DefaultCapBytes)
			if err != nil {
				t.Fatal(err)
			}
			if d.Kind != protocol.FileKindArchive || d.Status != protocol.FileDetailsReady || d.Format != parseFormat || d.Archive == nil {
				t.Fatalf("details = %+v", d)
			}
			a := d.Archive
			if len(a.Entries) != 1 || a.TotalSize != 5 {
				t.Fatalf("archive = %+v", a)
			}
			e := a.Entries[0]
			if e.Name != "hello.txt" || e.Size != 5 || e.Directory || e.Mode != "-rw-r-----" || e.ModifiedAt == nil || !e.ModifiedAt.Equal(archiveFixtureTime()) {
				t.Fatalf("entry = %+v", e)
			}
			if format == "zip" || parseFormat == "rar" {
				if e.CompressedSize == nil || *e.CompressedSize != 5 || a.CompressedSize == nil || *a.CompressedSize != 5 {
					t.Fatalf("compressed sizes = %+v / %+v", e.CompressedSize, a.CompressedSize)
				}
			} else if e.CompressedSize != nil || a.CompressedSize != nil {
				t.Fatal("tar has no per-entry compressed sizes")
			}
		})
	}
}

func TestArchive7zFixtures(t *testing.T) {
	for _, tt := range []struct {
		name        string
		count       int
		total       int64
		first       string
		firstSize   int64
		mode        string
		directory   bool
		packedEntry bool
	}{
		{"t0.7z", 2, 8, "bar", 4, "-rw-r--r--", false, true},
		{"t1.7z", 2, 8, "bar", 4, "-rw-r--r--", false, true},
		{"empty.7z", 10, 0, "01", 0, "drwxr-xr-x", true, false},
		{"file_and_empty.7z", 2, 21, "large", 21, "", false, true},
		{"lzma2.7z", 10, 36054, "01", 3572, "-rw-r--r--", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("testdata", "archive", tt.name))
			if err != nil {
				t.Fatal(err)
			}
			d, err := parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1)
			if err != nil {
				t.Fatal(err)
			}
			if d.Status != protocol.FileDetailsReady || d.Archive == nil {
				t.Fatalf("details = %+v", d)
			}
			a := d.Archive
			if len(a.Entries) != tt.count || a.TotalSize != tt.total || a.CompressedSize == nil {
				t.Fatalf("archive = %+v", a)
			}
			e := a.Entries[0]
			if e.Name != tt.first || e.Size != tt.firstSize || e.Mode != tt.mode || e.Directory != tt.directory || (e.CompressedSize != nil) != tt.packedEntry {
				t.Fatalf("first entry = %+v", e)
			}
			if tt.name == "t0.7z" || tt.name == "t1.7z" {
				if *a.CompressedSize != 8 || *e.CompressedSize != 4 || e.ModifiedAt == nil || !e.ModifiedAt.Equal(time.Date(2020, 7, 27, 8, 46, 42, 0, time.UTC)) {
					t.Fatalf("metadata = %+v", e)
				}
			}
		})
	}
}

func TestArchiveEmpty(t *testing.T) {
	var z bytes.Buffer
	w := zip.NewWriter(&z)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		format string
		data   []byte
	}{
		{"zip", z.Bytes()}, {"tar", make([]byte, 1024)}, {"7z", archive7TestHeader(nil)},
	} {
		d, err := parseArchive(bytes.NewReader(tt.data), int64(len(tt.data)), tt.format, 1)
		if err != nil {
			t.Fatalf("%s: %v", tt.format, err)
		}
		if d.Archive == nil || len(d.Archive.Entries) != 0 || d.Archive.TotalSize != 0 {
			t.Fatalf("%s: %+v", tt.format, d)
		}
	}
}

func TestArchiveTruncatedPayload(t *testing.T) {
	for _, format := range []string{"tar", "rar4", "rar5"} {
		b := archiveFixture(t, format, 1<<16)
		if strings.HasPrefix(format, "rar") {
			format = "rar"
		}
		if _, err := parseArchive(bytes.NewReader(b[:4096]), 4096, format, DefaultCapBytes); err == nil {
			t.Fatalf("accepted truncated %s payload", format)
		}
	}
}

func TestArchiveRARSkipsCompressedData(t *testing.T) {
	// Replace RAR 4's stored method with a compressed method and leave the
	// payload invalid. Listing must never initialize or read its decompressor.
	b := archiveFixture(t, "rar4", 5)
	const fileHeader = 20
	b[45] = 0x31
	end := fileHeader + int(binary.LittleEndian.Uint16(b[fileHeader+5:]))
	binary.LittleEndian.PutUint16(b[fileHeader:], uint16(crc32.ChecksumIEEE(b[fileHeader+2:end])))
	d, err := parseArchive(bytes.NewReader(b), int64(len(b)), "rar", 1)
	if err != nil {
		t.Fatal(err)
	}
	if d.Archive == nil || d.Archive.TotalSize != 5 {
		t.Fatalf("details = %+v", d)
	}
}

func TestArchive7zLZMAHeader(t *testing.T) {
	// Exercise raw LZMA and LZMA2 headers, including dictionary growth from
	// a distant repeated string and a forged large dictionary on short input.
	var data bytes.Buffer
	for i := range 16384 {
		_ = binary.Write(&data, binary.LittleEndian, uint64(i*7919))
	}
	want := append(bytes.Clone(data.Bytes()), data.Bytes()...)
	for _, lzma2 := range []bool{false, true} {
		var packed bytes.Buffer
		var w io.WriteCloser
		var err error
		if lzma2 {
			w, err = lzma.NewWriter2(&packed)
		} else {
			w, err = lzma.NewWriter(&packed)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(want); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		var props []byte
		p := packed.Bytes()
		if !lzma2 {
			props, p = bytes.Clone(p[:5]), p[13:]
		}
		coder := archive7Coder{id: []byte{3, 1, 1}, props: props}
		if lzma2 {
			coder = archive7Coder{id: []byte{0x21}, props: []byte{22}}
		}
		file := append(make([]byte, 32), p...)
		got, err := archive7Decode(bytes.NewReader(file), int64(len(file)), 0, uint64(len(p)), uint64(len(want)), coder)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("decoded header differs")
		}
		// A declared 4 GiB dictionary must not allocate 4 GiB on truncated input.
		source := io.NewSectionReader(bytes.NewReader(p[:8]), 0, 8)
		if _, err := archive7DecodeLZMA(source, math.MaxInt64, math.MaxUint32, props); err == nil {
			t.Fatal("accepted truncated encoded header")
		}
	}
}

func TestArchiveLargeSeekOnly(t *testing.T) {
	const payloadSize = 100 << 20
	for _, format := range []string{"zip", "tar", "rar4", "rar5"} {
		t.Run(format, func(t *testing.T) {
			// Generate actual stored bytes; the parser must seek past the payload.
			data := archiveFixture(t, format, payloadSize)
			r := &archiveCountingReader{ReaderAt: bytes.NewReader(data)}
			parseFormat := format
			if strings.HasPrefix(format, "rar") {
				parseFormat = "rar"
			}
			d, err := parseArchive(r, int64(len(data)), parseFormat, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(data) < payloadSize || d.Archive == nil || d.Archive.TotalSize != payloadSize || len(d.Archive.Entries) != 1 {
				t.Fatalf("details = %+v", d)
			}
			if r.read >= 1<<20 {
				t.Fatalf("read %d bytes, require less than 1 MiB", r.read)
			}
		})
	}
}

func TestArchiveCompressedTarCapBeforeRead(t *testing.T) {
	r := &archiveCountingReader{ReaderAt: bytes.NewReader(nil)}
	d, err := parseArchive(r, 100, "tar.gz", 99)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != protocol.FileDetailsOverCap || d.CapBytes != 99 || d.Archive != nil || r.calls != 0 {
		t.Fatalf("details = %+v, reads = %d", d, r.calls)
	}
}

func TestArchiveCompressedTarChecksum(t *testing.T) {
	b := archiveFixture(t, "tar.gz", 5)
	b[len(b)-8] ^= 1
	if _, err := parseArchive(bytes.NewReader(b), int64(len(b)), "tar.gz", DefaultCapBytes); err == nil {
		t.Fatal("accepted damaged gzip checksum")
	}
}

func TestArchive7zLargeHeaderOnly(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "archive", "t0.7z"))
	if err != nil {
		t.Fatal(err)
	}
	const size = 100 << 20
	header := b[40:]
	start := bytes.Clone(b[:32])
	binary.LittleEndian.PutUint64(start[12:], size-32-uint64(len(header)))
	binary.LittleEndian.PutUint32(start[8:], crc32.ChecksumIEEE(start[12:]))
	r := &archiveCountingReader{ReaderAt: archiveSparse7z{start, header, size}}
	d, err := parseArchive(r, size, "7z", 1)
	if err != nil {
		t.Fatal(err)
	}
	if d.Archive == nil || d.Archive.TotalSize != 8 || len(d.Archive.Entries) != 2 || r.read >= 1<<20 {
		t.Fatalf("details = %+v, read = %d", d, r.read)
	}
}

type archiveSparse7z struct {
	start, header []byte
	size          int64
}

func (r archiveSparse7z) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off > r.size {
		return 0, io.EOF
	}
	n := min(int64(len(p)), r.size-off)
	clear(p[:n])
	for i := range p[:n] {
		pos := off + int64(i)
		if pos < int64(len(r.start)) {
			p[i] = r.start[pos]
		}
		if pos >= r.size-int64(len(r.header)) {
			p[i] = r.header[pos-(r.size-int64(len(r.header)))]
		}
	}
	if n < int64(len(p)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

func TestArchiveMalformed(t *testing.T) {
	for _, format := range []string{"zip", "tar", "tar.gz", "7z", "rar"} {
		t.Run(format, func(t *testing.T) {
			if _, err := parseArchive(bytes.NewReader([]byte("broken")), 6, format, DefaultCapBytes); err == nil {
				t.Fatal("accepted malformed archive")
			}
		})
	}
	t.Run("ZIP64 overflow", func(t *testing.T) {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		f, err := w.CreateRaw(&zip.FileHeader{Name: "huge", Method: zip.Store, UncompressedSize64: math.MaxUint64})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(nil); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := parseArchive(bytes.NewReader(b.Bytes()), int64(b.Len()), "zip", 1); err == nil {
			t.Fatal("accepted overflowing size")
		}
	})
}

func TestArchive7zUntrustedLengths(t *testing.T) {
	for _, header := range [][]byte{
		{1, 5, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},        // huge files count
		{1, 4, 6, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},  // huge packed stream count
		{1, 5, 1, 17, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, // huge property size
	} {
		b := archive7TestHeader(header)
		if _, err := parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1); err == nil {
			t.Fatal("accepted invalid length")
		}
	}
	b := archive7TestHeader([]byte{1, 0})
	binary.LittleEndian.PutUint64(b[12:], math.MaxUint64)
	binary.LittleEndian.PutUint32(b[8:], crc32.ChecksumIEEE(b[12:32]))
	if _, err := parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1); err == nil {
		t.Fatal("accepted overflowing offset")
	}
}

func FuzzArchive7zHeader(f *testing.F) {
	f.Add([]byte{1, 0})
	f.Add([]byte{1, 5, 1, 17, 5, 0, 'a', 0, 0, 0, 0, 0})
	f.Add(archive7DuplicateEmptyStreamHeader())
	f.Fuzz(func(t *testing.T, header []byte) {
		b := archive7TestHeader(header)
		_, _ = parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1)
	})
}

func archive7DuplicateEmptyStreamHeader() []byte {
	// Reviewer reproduction: replacing EmptyStream after EmptyFile used to
	// leave EmptyFile shorter than the empty-stream index set and panic.
	return []byte{0x01, 0x05, 0x02, 0x0e, 0x01, 0x80, 0x0f, 0x01, 0x80, 0x0e, 0x01, 0xc0, 0x11, 0x09, 0x00, 0x61, 0x00, 0x00, 0x00, 0x62, 0x00, 0x00, 0x00, 0x00, 0x00}
}

func TestArchive7zDuplicateProperties(t *testing.T) {
	for _, tt := range []struct{ name, header, want string }{
		{"EmptyStream after EmptyFile", hex.EncodeToString(archive7DuplicateEmptyStreamHeader()), "duplicate 7z file property 14"},
		{"EmptyFile", "0105020e01c00f01800f01800000", "duplicate 7z file property 15"},
		{"Name", "010502110900610000006200000011090061000000620000000000", "duplicate 7z file property 17"},
		{"MTime", "010502140300000014030000000000", "duplicate 7z file property 20"},
		{"Attributes", "010502150300000015030000000000", "duplicate 7z file property 21"},
		{"ignored optional metadata", "0105022a002a000000", "duplicate 7z file property 42"},
		{"PackInfo", "0104060000090006000009000000", "duplicate 7z streams property 6"},
		{"UnpackInfo", "0104070b00000c00070b00000c000000", "duplicate 7z streams property 7"},
		{"SubStreamsInfo", "0104070b00000c00080008000000", "duplicate 7z streams property 8"},
		{"MainStreamsInfo", "010400040000", "duplicate 7z header property 4"},
		{"FilesInfo", "0105000005000000", "duplicate 7z header property 5"},
		{"ArchiveProperties", "01022a002a000000", "duplicate 7z archive property 42"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header, err := hex.DecodeString(tt.header)
			if err != nil {
				t.Fatal(err)
			}
			b := archive7TestHeader(header)
			d, err := parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("details = %+v, error = %v; want %q", d, err, tt.want)
			}
			if d.Archive != nil {
				t.Fatal("returned partial archive details")
			}
		})
	}
}

func TestArchive7zDependentPropertyOrder(t *testing.T) {
	for _, tt := range []struct{ name, header, want string }{
		{"EmptyFile before EmptyStream", "0105020f01800e01c00000", "requires preceding EmptyStream"},
		{"Anti before EmptyStream", "0105021001800e01c00000", "requires preceding EmptyStream"},
		{"streams after files", "01050000040000", "header property 4 is out of order"},
		{"PackInfo after UnpackInfo", "0104070b00000c0006000009000000", "stream property 6 is out of order"},
		{"SubStreamsInfo without UnpackInfo", "010408000000", "SubStreamsInfo requires UnpackInfo"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header, err := hex.DecodeString(tt.header)
			if err != nil {
				t.Fatal(err)
			}
			b := archive7TestHeader(header)
			if _, err := parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v; want %q", err, tt.want)
			}
		})
	}
}

func TestArchive7zDependentBitsets(t *testing.T) {
	for _, tt := range []struct {
		name       string
		properties []byte
		wantError  string
	}{
		{"empty files and anti", []byte{14, 1, 0xc0, 15, 1, 0x80, 16, 1, 0x40}, ""},
		{"repeated padding", []byte{25, 0, 14, 1, 0xc0, 25, 0, 15, 1, 0x80}, ""},
		{"short EmptyStream", []byte{14, 0}, "unexpected EOF"},
		{"short EmptyFile", []byte{14, 1, 0xc0, 15, 0}, "unexpected EOF"},
		{"short Anti", []byte{14, 1, 0xc0, 16, 0}, "unexpected EOF"},
		{"long EmptyFile", []byte{14, 1, 0xc0, 15, 2, 0x80, 0}, "trailing 7z file property 15 data"},
		{"long Anti", []byte{14, 1, 0xc0, 16, 2, 0x80, 0}, "trailing 7z file property 16 data"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header := append([]byte{1, 5, 2}, tt.properties...)
			header = append(header, 17, 9, 0, 'a', 0, 0, 0, 'b', 0, 0, 0, 0, 0)
			b := archive7TestHeader(header)
			d, err := parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1)
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("error = %v; want %q", err, tt.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if d.Archive == nil || len(d.Archive.Entries) != 2 || d.Archive.Entries[0].Directory || !d.Archive.Entries[1].Directory {
				t.Fatalf("details = %+v", d)
			}
		})
	}
}

func FuzzArchive7zFileProperties(f *testing.F) {
	f.Add([]byte{14, 1, 0xc0, 15, 1, 0x80, 14, 1, 0xc0})
	f.Add([]byte{20, 3, 0, 0, 0, 20, 3, 0, 0, 0})
	f.Add([]byte{21, 3, 0, 0, 0, 21, 3, 0, 0, 0})
	f.Add([]byte{15, 1, 0x80, 14, 1, 0xc0})
	f.Fuzz(func(t *testing.T, properties []byte) {
		header := append([]byte{1, 5, 2}, properties...)
		// Keep valid names and the terminal structure available while mutating
		// property bodies, order and duplicate IDs before them.
		header = append(header, 17, 9, 0, 'a', 0, 0, 0, 'b', 0, 0, 0, 0, 0)
		b := archive7TestHeader(header)
		_, _ = parseArchive(bytes.NewReader(b), int64(len(b)), "7z", 1)
	})
}

func archive7TestHeader(header []byte) []byte {
	b := make([]byte, 32)
	copy(b, "7z\xbc\xaf\x27\x1c\x00\x04")
	binary.LittleEndian.PutUint64(b[20:], uint64(len(header)))
	binary.LittleEndian.PutUint32(b[28:], crc32.ChecksumIEEE(header))
	binary.LittleEndian.PutUint32(b[8:], crc32.ChecksumIEEE(b[12:]))
	return append(b, header...)
}

type archiveCountingReader struct {
	io.ReaderAt
	read, calls int
}

func (r *archiveCountingReader) ReadAt(b []byte, off int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(b, off)
	r.calls++
	r.read += n
	return n, err
}

func archiveFixtureTime() time.Time { return time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC) }

func archiveFixture(t *testing.T, format string, size int) []byte {
	t.Helper()
	data := bytes.Repeat([]byte{'x'}, size)
	var b bytes.Buffer
	switch format {
	case "zip":
		w := zip.NewWriter(&b)
		h := &zip.FileHeader{Name: "hello.txt", Method: zip.Store, Modified: archiveFixtureTime()}
		h.SetMode(0o640)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	case "tar", "tar.gz":
		var dst io.Writer = &b
		var gz *gzip.Writer
		if format == "tar.gz" {
			gz = gzip.NewWriter(&b)
			dst = gz
		}
		w := tar.NewWriter(dst)
		if err := w.WriteHeader(&tar.Header{Name: "hello.txt", Mode: 0o640, Size: int64(size), ModTime: archiveFixtureTime()}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if gz != nil {
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
		}
	case "rar4":
		b.WriteString("Rar!\x1a\x07\x00")
		b.Write(archiveRAR4Block(0x73, 0, make([]byte, 6)))
		h := binary.LittleEndian.AppendUint32(nil, uint32(size))
		h = binary.LittleEndian.AppendUint32(h, uint32(size))
		h = append(h, 3) // Unix
		h = binary.LittleEndian.AppendUint32(h, crc32.ChecksumIEEE(data))
		local := archiveFixtureTime().In(time.Local)
		tm := uint32((local.Year()-1980)<<25 | int(local.Month())<<21 | local.Day()<<16 | local.Hour()<<11 | local.Minute()<<5 | local.Second()/2)
		h = binary.LittleEndian.AppendUint32(h, tm)
		h = append(h, 20, 0x30) // version 2, stored
		h = binary.LittleEndian.AppendUint16(h, 9)
		h = binary.LittleEndian.AppendUint32(h, 0o100640)
		h = append(h, "hello.txt"...)
		b.Write(archiveRAR4Block(0x74, 0x8000, h))
		b.Write(data)
		b.Write(archiveRAR4Block(0x7b, 0, nil))
	case "rar5":
		b.WriteString("Rar!\x1a\x07\x01\x00")
		b.Write(archiveRAR5Block([]byte{1, 0, 0}))
		h := []byte{2, 2} // File, has data
		h = binary.AppendUvarint(h, uint64(size))
		h = append(h, 6) // mtime and CRC
		h = binary.AppendUvarint(h, uint64(size))
		h = binary.AppendUvarint(h, 0o100640)
		h = binary.LittleEndian.AppendUint32(h, uint32(archiveFixtureTime().Unix()))
		h = binary.LittleEndian.AppendUint32(h, crc32.ChecksumIEEE(data))
		h = append(h, 0, 1, 9) // stored, Unix, name length
		h = append(h, "hello.txt"...)
		b.Write(archiveRAR5Block(h))
		b.Write(data)
		b.Write(archiveRAR5Block([]byte{5, 0, 0}))
	default:
		t.Fatalf("unknown test format %q", format)
	}
	return b.Bytes()
}

func archiveRAR4Block(kind byte, flags uint16, data []byte) []byte {
	b := []byte{kind}
	b = binary.LittleEndian.AppendUint16(b, flags)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(data)+7))
	b = append(b, data...)
	return append(binary.LittleEndian.AppendUint16(nil, uint16(crc32.ChecksumIEEE(b))), b...)
}

func archiveRAR5Block(data []byte) []byte {
	b := binary.AppendUvarint(nil, uint64(len(data)))
	b = append(b, data...)
	return append(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)), b...)
}
