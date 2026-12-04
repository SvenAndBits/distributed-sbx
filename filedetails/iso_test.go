package filedetails

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func isoFixture(t *testing.T, name string) []byte {
	t.Helper()
	p, err := os.ReadFile(filepath.Join("testdata", "iso", name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestISOFixtures(t *testing.T) {
	for _, tt := range []struct {
		name, format, mime string
		kind               protocol.FileKind
		streams, depth     int
	}{
		{"av.mp4", "mp4", "video/mp4", protocol.FileKindVideo, 2, 0},
		{"av.mov", "mov", "video/quicktime", protocol.FileKindVideo, 2, 0},
		{"tone.m4a", "m4a", "audio/mp4", protocol.FileKindAudio, 1, 0},
		{"red10.avif", "avif", "image/avif", protocol.FileKindImage, 0, 10},
		{"blue-exif.heic", "heic", "image/heic", protocol.FileKindImage, 0, 8},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := isoFixture(t, tt.name)
			d, err := parseISO(bytes.NewReader(p), int64(len(p)), "misleading.bin", DefaultCapBytes)
			if err != nil {
				t.Fatal(err)
			}
			if d.Kind != tt.kind || d.Status != protocol.FileDetailsReady || d.Format != tt.format || d.MIMEType != tt.mime {
				t.Fatalf("details: %+v", d)
			}
			if tt.kind == protocol.FileKindImage {
				if d.Image == nil || d.Image.Width != 64 || d.Image.Height != 48 || d.Image.BitDepth != tt.depth {
					t.Fatalf("image: %+v", d.Image)
				}
				if tt.format == "heic" {
					e := d.Image.EXIF
					if e == nil || e.Make != "Acme" || e.Model != "Camera" || e.ISO != 200 || e.Orientation != 6 || e.ExposureTime != 0.008 || e.Latitude == nil || *e.Latitude != -12.5 {
						t.Fatalf("EXIF: %+v", e)
					}
				}
				return
			}
			m := d.Media
			if m == nil || len(m.Streams) != tt.streams || math.Abs(m.Duration-0.4) > 0.001 || m.BitRate != int64(float64(len(p))*8/m.Duration) {
				t.Fatalf("media: %+v", m)
			}
			for _, stream := range m.Streams {
				if stream.Duration < 0.4 || stream.Duration > 0.43 || stream.BitRate <= 0 {
					t.Fatalf("stream timing/bitrate: %+v", stream)
				}
				switch stream.Kind {
				case protocol.FileKindVideo:
					if stream.Codec != "h264" || stream.Width != 64 || stream.Height != 48 || stream.FrameRate != 25 || stream.BitRate != 16820 {
						t.Fatalf("video: %+v", stream)
					}
				case protocol.FileKindAudio:
					if stream.Codec != "aac" || stream.SampleRate != 48000 || stream.Channels != 2 {
						t.Fatalf("audio: %+v", stream)
					}
				default:
					t.Fatalf("unexpected stream: %+v", stream)
				}
			}
		})
	}
}

type isoCountReader struct {
	io.ReaderAt
	read, maxEnd int64
}

func (r *isoCountReader) ReadAt(p []byte, offset int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(p, offset)
	r.read += int64(n)
	r.maxEnd = max(r.maxEnd, offset+int64(n))
	return n, err
}

func isoTestBox(kind string, data []byte) []byte {
	p := make([]byte, len(data)+8)
	binary.BigEndian.PutUint32(p, uint32(len(p)))
	copy(p[4:], kind)
	copy(p[8:], data)
	return p
}

func TestISOLargeMoovFirstReadsOnlyHeaders(t *testing.T) {
	p := isoFixture(t, "av.mp4")
	r := isoReader{bytes.NewReader(p), int64(len(p))}
	var header []byte
	if err := r.boxes(0, int64(len(p)), func(b isoBox) error {
		if b.kind == "ftyp" || b.kind == "moov" {
			header = append(header, isoTestBox(b.kind, p[b.start:b.end])...)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Preconditions: the real fixture's complete movie index precedes a new 4 GiB
	// sparse mdat. No media samples are required by the metadata parser.
	if len(header) == 0 || !bytes.Contains(header, []byte("moov")) {
		t.Fatal("fixture has no movie index")
	}
	f, err := os.CreateTemp(t.TempDir(), "large-*.mp4")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	const payloadSize int64 = 4 << 30
	mdat := make([]byte, 16)
	binary.BigEndian.PutUint32(mdat, 1)
	copy(mdat[4:], "mdat")
	binary.BigEndian.PutUint64(mdat[8:], uint64(payloadSize+16))
	header = append(header, mdat...)
	if _, err := f.Write(header); err != nil {
		t.Fatal(err)
	}
	size := int64(len(header)) + payloadSize
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	stat, err := f.Stat()
	if err != nil || stat.Size() != size {
		t.Fatalf("sparse fixture: %v %v", stat, err)
	}
	counted := &isoCountReader{ReaderAt: f}
	d, err := parseISO(counted, size, "large.mp4", 1)
	if err != nil || d.Status != protocol.FileDetailsReady || d.Media == nil || len(d.Media.Streams) != 2 {
		t.Fatalf("large media: %+v %v", d, err)
	}
	if counted.read > 64<<10 || counted.maxEnd > int64(len(header)) {
		t.Fatalf("read media payload: %d bytes, end %d, header end %d", counted.read, counted.maxEnd, len(header))
	}
	t.Logf("read %d metadata bytes from %d-byte file; last read ends at header byte %d", counted.read, size, counted.maxEnd)
}

func TestISOImageCapSkipsPropertiesAndEXIF(t *testing.T) {
	for _, name := range []string{"red10.avif", "blue-exif.heic"} {
		p := isoFixture(t, name)
		counted := &isoCountReader{ReaderAt: bytes.NewReader(p)}
		d, err := parseISO(counted, int64(len(p)), name, 1)
		if err != nil || d.Status != protocol.FileDetailsOverCap || d.CapBytes != 1 || d.Image != nil || counted.read > 128 {
			t.Fatalf("over cap: %+v %v; read %d", d, err, counted.read)
		}
	}
}

func TestISOLegacyMOVAndCompatibleBrands(t *testing.T) {
	p := isoFixture(t, "av.mov")
	r := isoReader{bytes.NewReader(p), int64(len(p))}
	var legacy []byte
	if err := r.boxes(0, int64(len(p)), func(b isoBox) error {
		if b.kind == "moov" {
			legacy = isoTestBox(b.kind, p[b.start:b.end])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err := parseISO(bytes.NewReader(legacy), int64(len(legacy)), "wrong.mp4", 1)
	if err != nil || d.Format != "mov" || d.Kind != protocol.FileKindVideo {
		t.Fatalf("legacy MOV: %+v %v", d, err)
	}
	// AVIF is sometimes advertised only as a compatible brand after mif1.
	p = isoFixture(t, "red10.avif")
	copy(p[8:12], "mif1")
	d, err = parseISO(bytes.NewReader(p), int64(len(p)), "wrong.mov", DefaultCapBytes)
	if err != nil || d.Format != "avif" {
		t.Fatalf("compatible AVIF: %+v %v", d, err)
	}
}

func TestISOMalformedBoxes(t *testing.T) {
	for _, p := range [][]byte{
		{0, 0, 0, 7, 'm', 'o', 'o', 'v'},
		{0, 0, 0, 9, 'm', 'o', 'o', 'v'},
		{0, 0, 0, 1, 'm', 'o', 'o', 'v'},
		{0, 0, 0, 1, 'm', 'o', 'o', 'v', 255, 255, 255, 255, 255, 255, 255, 255},
		isoTestBox("ftyp", []byte("isom")),
		isoTestBox("moov", []byte{0, 0, 0, 20, 't', 'r', 'a', 'k'}),
		isoTestBox("moov", nil),
	} {
		if _, err := parseISO(bytes.NewReader(p), int64(len(p)), "", DefaultCapBytes); err == nil {
			t.Fatalf("accepted malformed ISO: %x", p)
		}
	}
}

func TestISODurationVersions(t *testing.T) {
	for _, version := range []byte{0, 1} {
		p := make([]byte, 32)
		p[0] = version
		if version == 0 {
			binary.BigEndian.PutUint32(p[12:], 1000)
			binary.BigEndian.PutUint32(p[16:], 1250)
		} else {
			binary.BigEndian.PutUint32(p[20:], 1000)
			binary.BigEndian.PutUint64(p[24:], 1250)
		}
		r := isoReader{bytes.NewReader(p), int64(len(p))}
		b := isoBox{"mdhd", 0, int64(len(p))}
		got, err := r.duration(b)
		if err != nil || got != 1.25 {
			t.Fatalf("version %d: %v %v", version, got, err)
		}
		clear(p)
		p[0] = version
		if _, err := r.duration(b); err == nil {
			t.Fatal("accepted zero timescale")
		}
	}
}

func TestISOMalformedIndexes(t *testing.T) {
	for _, name := range []string{"av.mp4", "red10.avif", "blue-exif.heic"} {
		original := isoFixture(t, name)
		for _, kind := range []string{"stsz", "stsd", "stts", "ipma", "iloc"} {
			if kind == "iloc" && name != "blue-exif.heic" {
				// Item locations are read only for EXIF, not for encoded image pixels.
				continue
			}
			p := bytes.Clone(original)
			index := bytes.Index(p, []byte(kind))
			if index < 0 {
				continue
			}
			// Preconditions: overwrite the selected index's declared count/widths,
			// leaving the real enclosing boxes and their sizes intact.
			clear(p[index+4 : index+8])
			for i := index + 8; i < min(index+16, len(p)); i++ {
				p[i] = 255
			}
			if kind == "stsz" {
				clear(p[index+8 : index+12]) // zero fixed sample size means count entries follow
			}
			if _, err := parseISO(bytes.NewReader(p), int64(len(p)), "", DefaultCapBytes); err == nil {
				t.Fatalf("accepted malformed %s in %s", kind, name)
			}
		}
	}
}

func TestISOQuickTimeAudioSampleVersions(t *testing.T) {
	for _, version := range []uint16{0, 1, 2} {
		length := 28
		switch version {
		case 1:
			length = 44
		case 2:
			length = 64
		}
		entry := make([]byte, length)
		binary.BigEndian.PutUint16(entry[8:], version)
		binary.BigEndian.PutUint16(entry[16:], 2)
		binary.BigEndian.PutUint16(entry[18:], 16)
		binary.BigEndian.PutUint32(entry[24:], 48000<<16)
		if version == 2 {
			binary.BigEndian.PutUint64(entry[32:], math.Float64bits(96000))
			binary.BigEndian.PutUint32(entry[40:], 6)
			binary.BigEndian.PutUint32(entry[48:], 24)
		}
		btrt := make([]byte, 12)
		binary.BigEndian.PutUint32(btrt[8:], 128000)
		entry = append(entry, isoTestBox("btrt", btrt)...)
		payload := make([]byte, 8)
		binary.BigEndian.PutUint32(payload[4:], 1)
		payload = append(payload, isoTestBox("lpcm", entry)...)
		r := isoReader{bytes.NewReader(payload), int64(len(payload))}
		s := protocol.FileMediaStream{Kind: protocol.FileKindAudio}
		if err := r.sampleDescriptions(isoBox{"stsd", 0, int64(len(payload))}, &s); err != nil {
			t.Fatal(err)
		}
		rate, channels, depth := 48000, 2, 16
		if version == 2 {
			rate, channels, depth = 96000, 6, 24
		}
		if s.Codec != "lpcm" || s.SampleRate != rate || s.Channels != channels || s.BitDepth != depth || s.BitRate != 128000 {
			t.Fatalf("version %d: %+v", version, s)
		}
	}
}

func TestISOConstantSampleSize(t *testing.T) {
	p := make([]byte, 12)
	binary.BigEndian.PutUint32(p[4:], 1024)
	binary.BigEndian.PutUint32(p[8:], 1_000_000)
	r := isoReader{bytes.NewReader(p), int64(len(p))}
	total, err := r.sampleSizes(isoBox{"stsz", 0, int64(len(p))})
	if err != nil || total != 1_024_000_000 {
		t.Fatalf("constant samples: %d %v", total, err)
	}
}

func TestISOElementaryStreamDescriptors(t *testing.T) {
	descriptor := func(tag byte, p []byte) []byte {
		// The MPEG-4 expandable-size encoding permits padded four-byte lengths.
		return append([]byte{tag, 0x80, 0x80, 0x80, byte(len(p))}, p...)
	}
	configBits := func(value string) []byte {
		p := make([]byte, (len(value)+7)/8)
		for i, bit := range value {
			if bit == '1' {
				p[i/8] |= 1 << (7 - i%8)
			}
		}
		return p
	}
	for _, tt := range []struct {
		name, bits, codec string
		object            byte
		rate, channels    int
		invalid           bool
	}{
		{"aac-lc", "00010" + "0011" + "0010", "aac", 0x40, 48000, 2, false},
		{"he-aac", "00101" + "0111" + "0010" + "0100" + "00010", "aac", 0x40, 44100, 2, false},
		{"explicit-rate", "00010" + "1111" + "000000010111011100000000" + "0111", "aac", 0x40, 96000, 8, false},
		{"mp3", "", "mp3", 0x6b, 44100, 2, false},
		{"reserved-rate", "00010" + "1101" + "0010", "", 0x40, 0, 0, true},
		{"truncated-config", "00010001", "", 0x40, 0, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			decoder := []byte{tt.object, 0x15, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0xf4, 0}
			if tt.bits != "" {
				decoder = append(decoder, descriptor(5, configBits(tt.bits))...)
			}
			// Include each optional ES field: dependency, URL, OCR ID.
			es := append([]byte{0, 1, 0xe0, 0, 1, 3, 'u', 'r', 'l', 0, 2}, descriptor(4, decoder)...)
			p := append(make([]byte, 4), descriptor(3, es)...)
			r := isoReader{bytes.NewReader(p), int64(len(p))}
			stream := protocol.FileMediaStream{SampleRate: 44100, Channels: 2}
			err := r.elementaryStream(isoBox{"esds", 0, int64(len(p))}, &stream)
			if tt.invalid {
				if err == nil {
					t.Fatal("accepted invalid audio configuration")
				}
				return
			}
			if err != nil || stream.Codec != tt.codec || stream.SampleRate != tt.rate || stream.Channels != tt.channels || stream.BitRate != 128000 {
				t.Fatalf("stream: %+v %v", stream, err)
			}
		})
	}
	for _, p := range [][]byte{{3, 0x80, 0x80, 0x80, 0x80}, {3, 127}, {4, 0}, {3}} {
		cursor := isoCursor{data: p}
		cursor.descriptor(3)
		if cursor.err == nil {
			t.Fatalf("accepted malformed descriptor: %x", p)
		}
	}
}

func TestISOHEIFItemExtents(t *testing.T) {
	// iloc version 1, 32-bit offsets/lengths/base/index, item 2, idat construction.
	// The EXIF item spans two discontiguous extents in the idat box.
	p := []byte{1, 0, 0, 0, 0x44, 0x44, 0, 1, 0, 2, 0, 1, 0, 0}
	p = binary.BigEndian.AppendUint32(p, 2) // base offset
	p = binary.BigEndian.AppendUint16(p, 2) // extents
	for _, offset := range []uint32{1, 7} {
		p = binary.BigEndian.AppendUint32(p, 0) // extent index
		p = binary.BigEndian.AppendUint32(p, offset)
		p = binary.BigEndian.AppendUint32(p, 3)
	}
	end := int64(len(p))
	p = append(p, []byte("---abc---def")...)
	r := isoReader{bytes.NewReader(p), int64(len(p))}
	item, err := r.imageItem(isoBox{"iloc", 0, end}, isoBox{"idat", end, int64(len(p))}, 2)
	if err != nil || string(item) != "abcdef" {
		t.Fatalf("idat extents: %q %v", item, err)
	}
	for _, offset := range []int{11, 12, 25} {
		bad := bytes.Clone(p)
		bad[offset] = 255 // unsupported construction, external reference or invalid extent
		reader := isoReader{bytes.NewReader(bad), int64(len(bad))}
		if _, err := reader.imageItem(isoBox{"iloc", 0, end}, isoBox{"idat", end, int64(len(bad))}, 2); err == nil {
			t.Fatalf("accepted malformed item at byte %d", offset)
		}
	}
}

func TestISOWideImagePropertyAssociations(t *testing.T) {
	p := []byte{1, 0, 0, 1} // version 1 has 32-bit item IDs; flag 1 has 15-bit property indexes
	p = binary.BigEndian.AppendUint32(p, 2)
	for _, id := range []uint32{2, 70000} {
		p = binary.BigEndian.AppendUint32(p, id)
		p = append(p, 1)
		property := uint16(3)
		if id == 70000 {
			property = 0x8000 | 130 // essential flag is not part of the property index
		}
		p = binary.BigEndian.AppendUint16(p, property)
	}
	r := isoReader{bytes.NewReader(p), int64(len(p))}
	selected, err := r.imageAssociations(isoBox{"ipma", 0, int64(len(p))}, 70000)
	if err != nil || len(selected) != 1 || !selected[130] {
		t.Fatalf("wide associations: %v %v", selected, err)
	}
}

func TestISOPrimaryImageProperties(t *testing.T) {
	p := isoFixture(t, "red10.avif")
	r := isoReader{bytes.NewReader(p), int64(len(p))}
	var top []byte
	err := r.boxes(0, int64(len(p)), func(b isoBox) error {
		if b.kind != "meta" {
			top = append(top, isoTestBox(b.kind, p[b.start:b.end])...)
			return nil
		}
		meta := make([]byte, 4)
		err := r.children(b, 4, func(child isoBox) error {
			data := p[child.start:child.end]
			if child.kind == "iprp" {
				var iprp []byte
				err := r.children(child, 0, func(property isoBox) error {
					data := p[property.start:property.end]
					if property.kind == "ipco" {
						// A thumbnail's unassociated malformed ispe must not replace
						// or invalidate the primary image's dimensions.
						data = append(bytes.Clone(data), isoTestBox("ispe", nil)...)
					}
					iprp = append(iprp, isoTestBox(property.kind, data)...)
					return nil
				})
				if err != nil {
					return err
				}
				data = iprp
			}
			meta = append(meta, isoTestBox(child.kind, data)...)
			return nil
		})
		top = append(top, isoTestBox("meta", meta)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := parseISO(bytes.NewReader(top), int64(len(top)), "", DefaultCapBytes)
	if err != nil || d.Image == nil || d.Image.Width != 64 || d.Image.Height != 48 {
		t.Fatalf("primary properties: %+v %v", d, err)
	}
}

func FuzzISOBoxes(f *testing.F) {
	for _, name := range []string{"av.mp4", "red10.avif", "blue-exif.heic"} {
		p, err := os.ReadFile(filepath.Join("testdata", "iso", name))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p []byte) {
		_, _ = parseISO(bytes.NewReader(p), int64(len(p)), "", DefaultCapBytes)
	})
}
