package filedetails

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"os"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func audioFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/audio/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAudioFixtures(t *testing.T) {
	// Fixtures: ffmpeg -f lavfi -i sine=frequency=440:sample_rate=44100:duration=0.25
	// with libmp3lame -q:a 4, flac, pcm_s16le, libvorbis or aac -f adts.
	// Opus uses libopus and a 48000 Hz source. Reference sample counts:
	// PCM/FLAC/Vorbis 11025, Opus 12000 after pre-skip, ADTS 12*1024.
	// MP3 has 11 MPEG frames (gapless encoder trim is not a Xing duration field).
	for _, tc := range []struct {
		name, format, codec string
		rate, depth         int
		duration            float64
	}{
		{"tone.mp3", "mp3", "mp3", 44100, 0, 11 * 1152.0 / 44100},
		{"tone.flac", "flac", "flac", 44100, 16, .25},
		{"tone.ogg", "ogg", "vorbis", 44100, 0, .25},
		{"tone.opus", "ogg", "opus", 48000, 0, .25},
		{"tone.wav", "wav", "pcm", 44100, 16, .25},
		{"tone.aac", "aac", "aac-lc", 44100, 0, 12 * 1024.0 / 44100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := audioFixture(t, tc.name)
			format, mime := audioSignature(b)
			if format != tc.format || mime == "" {
				t.Fatalf("signature = %q, %q", format, mime)
			}
			d, err := parseAudio(bytes.NewReader(b), int64(len(b)), format, 1)
			if err != nil {
				t.Fatal(err)
			}
			if d.Kind != protocol.FileKindAudio || d.Status != protocol.FileDetailsReady || d.Format != format || d.MIMEType != mime || d.Media == nil || len(d.Media.Streams) != 1 {
				t.Fatalf("details = %+v", d)
			}
			s := d.Media.Streams[0]
			if s.Kind != protocol.FileKindAudio || s.Codec != tc.codec || s.SampleRate != tc.rate || s.Channels != 1 || s.BitDepth != tc.depth || math.Abs(s.Duration-tc.duration) > 1e-8 || s.BitRate <= 0 || d.Media.Duration != s.Duration || d.Media.BitRate != s.BitRate {
				t.Fatalf("stream = %+v; want codec %s, rate %d, depth %d, duration %.12f", s, tc.codec, tc.rate, tc.depth, tc.duration)
			}
		})
	}
}

func TestAudioMP3VBRI(t *testing.T) {
	b := audioFixture(t, "tone.mp3")
	off, err := audioSkipID3(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	frame := b[off:]
	if string(frame[21:25]) != "Xing" { // Assert the fixture actually exercises VBR, not CBR estimation.
		t.Fatal("fixture has no Xing header")
	}
	f, err := audioMPEGHeader(frame)
	if err != nil {
		t.Fatal(err)
	}
	clear(frame[21:f.length])
	copy(frame[36:], "VBRI")
	binary.BigEndian.PutUint16(frame[40:], 1)
	binary.BigEndian.PutUint32(frame[46:], uint32(len(frame)))
	binary.BigEndian.PutUint32(frame[50:], 11)
	d, err := parseAudio(bytes.NewReader(b), int64(len(b)), "mp3", 1)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(d.Media.Duration-11*1152.0/44100) > 1e-8 {
		t.Fatalf("VBRI duration = %v", d.Media.Duration)
	}
}

func TestAudioSignatures(t *testing.T) {
	for _, tc := range []struct {
		b      []byte
		format string
	}{
		{[]byte{0xff, 0xfb, 0x90, 0}, "mp3"},
		{[]byte{0xff, 0xf3, 0x80, 0}, "mp3"},
		{[]byte{0xff, 0xf1, 0x50, 0x80, 0, 0xe0, 0}, "aac"},
		{[]byte{0xff, 0xf9, 0x50, 0x80, 0, 0xe0, 0}, "aac"},
		{[]byte{0xff, 0xff, 0xff, 0xff}, ""},
		{[]byte{0xff, 0xfd, 0x90, 0}, ""}, // MPEG Layer II is not MP3.
		{[]byte("RIFFxxxxWEBP"), ""},
		{[]byte("a.mp3"), ""},
	} {
		format, _ := audioSignature(tc.b)
		if format != tc.format {
			t.Errorf("%x: format %q, want %q", tc.b, format, tc.format)
		}
	}
}

func TestAudioMalformed(t *testing.T) {
	for _, name := range []string{"tone.mp3", "tone.flac", "tone.wav", "tone.ogg", "tone.opus", "tone.aac"} {
		t.Run(name, func(t *testing.T) {
			b := audioFixture(t, name)
			format, _ := audioSignature(b)
			for _, n := range []int{0, 3, 10, len(b) - 1} {
				// FLAC declares samples in STREAMINFO; the parser does not decode its frames.
				if format == "flac" && n > 42 {
					continue
				}
				if _, err := parseAudio(bytes.NewReader(b[:n]), int64(n), format, 1); err == nil {
					t.Errorf("accepted %s truncated to %d bytes", name, n)
				}
			}
		})
	}
}

// This is generated sparse file content, not a dependency stub: offsets between
// encoded headers contain zeroes and no memory proportional to size is allocated.
type audioSparseFile struct {
	size, readBytes int64
	prefix          []byte
}

func (r *audioSparseFile) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.size {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), r.size-off))
	clear(p[:n])
	for i := range p[:n] {
		pos := off + int64(i)
		if pos < int64(len(r.prefix)) {
			p[i] = r.prefix[pos]
		}
	}
	r.readBytes += int64(n)
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

type audioCountingReader struct {
	io.ReaderAt
	bytes, largest int64
}

func (r *audioCountingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(p, off)
	r.bytes += int64(n)
	r.largest = max(r.largest, int64(len(p)))
	return n, err
}

func TestAudioLargeFrameTraversal(t *testing.T) {
	const repeats = 1000
	aac := bytes.Repeat(audioFixture(t, "tone.aac"), repeats)
	mp3 := audioFixture(t, "tone.mp3")
	// The fixture has a 44-byte ID3 tag, a 182-byte Xing frame, and 11 audio
	// frames with changing bitrates. Remove the tag/count to exercise traversal.
	if string(mp3[:3]) != "ID3" || string(mp3[65:69]) != "Xing" {
		t.Fatal("MP3 fixture no longer has the documented layout")
	}
	mp3 = bytes.Repeat(mp3[44+182:], repeats)
	// More than 8192 CBR frames, with alternating 417/418-byte padding lengths.
	const cbrFrames = 9002
	var cbr []byte
	for i := range cbrFrames {
		frame := make([]byte, 417+i%2)
		copy(frame, []byte{0xff, 0xfb, 0x90 | byte(i%2)<<1, 0xc0})
		cbr = append(cbr, frame...)
	}
	for _, tc := range []struct {
		name, format string
		b            []byte
		samples      int64
		readLimit    int64
	}{
		{"ADTS", "aac", aac, repeats * 12 * 1024, repeats * 12 * 7},
		{"VBR without Xing", "mp3", mp3, repeats * 11 * 1152, repeats*11*4 + 2048},
		{"CBR", "mp3", cbr, cbrFrames * 1152, cbrFrames*4 + 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.b) <= 128<<10 {
				t.Fatal("test requires content beyond the former probe limit")
			}
			r := &audioCountingReader{ReaderAt: bytes.NewReader(tc.b)}
			d, err := parseAudio(r, int64(len(tc.b)), tc.format, 1)
			if err != nil {
				t.Fatal(err)
			}
			want := float64(tc.samples) / 44100
			if math.Abs(d.Media.Duration-want) > 1e-8 || d.Media.BitRate != int64(float64(len(tc.b))*8/want) {
				t.Fatalf("duration/bitrate = %+v; want duration %.12f", d.Media, want)
			}
			if r.bytes > tc.readLimit || r.largest > 2048 {
				t.Fatalf("read %d bytes, largest read %d; payloads were not skipped", r.bytes, r.largest)
			}
			// Corruption after the old probe boundary must not return partial facts.
			if _, err := parseAudio(bytes.NewReader(tc.b[:len(tc.b)-1]), int64(len(tc.b)-1), tc.format, 1); err == nil {
				t.Fatal("accepted truncated final frame")
			}
		})
	}
}

func TestAudioOggChains(t *testing.T) {
	vorbis, opus := audioFixture(t, "tone.ogg"), audioFixture(t, "tone.opus")
	for _, chains := range []int{2, 200} {
		var b []byte
		for i := range chains {
			part := bytes.Clone(vorbis)
			if i%2 != 0 {
				part = bytes.Clone(opus)
			}
			// Give each encoded logical stream a unique serial and recompute page
			// CRCs, preserving real codec payloads, clocks and pre-skip metadata.
			for off := 0; off < len(part); {
				header := 27 + int(part[off+26])
				length := header
				for _, v := range part[off+27 : off+header] {
					length += int(v)
				}
				page := part[off : off+length]
				binary.LittleEndian.PutUint32(page[14:], uint32(i+1))
				clear(page[22:26])
				var crc uint32
				for _, v := range page {
					crc ^= uint32(v) << 24
					for range 8 {
						if crc&0x80000000 != 0 {
							crc = crc<<1 ^ 0x04c11db7
						} else {
							crc <<= 1
						}
					}
				}
				binary.LittleEndian.PutUint32(page[22:], crc)
				off += length
			}
			b = append(b, part...)
		}
		if chains > 2 && len(b) <= 128<<10 {
			t.Fatal("test requires Ogg chains beyond the former probe limit")
		}
		r := &audioCountingReader{ReaderAt: bytes.NewReader(b)}
		d, err := parseAudio(r, int64(len(b)), "ogg", 1)
		if err != nil {
			t.Fatal(err)
		}
		wantDuration := float64(chains) * .25
		if d.Media.Duration != wantDuration || len(d.Media.Streams) != chains || d.Media.BitRate != int64(float64(len(b))*8/wantDuration) {
			t.Fatalf("chained details = %+v", d.Media)
		}
		for i, s := range d.Media.Streams {
			codec, rate := "vorbis", 44100
			if i%2 != 0 {
				codec, rate = "opus", 48000
			}
			if s.Kind != protocol.FileKindAudio || s.Codec != codec || s.SampleRate != rate || s.Duration != .25 || s.BitRate <= 0 {
				t.Fatalf("chain %d = %+v", i, s)
			}
		}
		if r.bytes >= int64(len(b))/8 || r.largest > 255 {
			t.Fatalf("Ogg read %d of %d bytes, largest %d", r.bytes, len(b), r.largest)
		}
	}
}

func TestAudioOggMultiplexed(t *testing.T) {
	vorbis, opus := audioFixture(t, "tone.ogg"), audioFixture(t, "tone.opus")
	if binary.LittleEndian.Uint32(vorbis[14:]) == binary.LittleEndian.Uint32(opus[14:]) {
		t.Fatal("multiplexed fixtures require distinct stream serials")
	}
	firstPageLength := func(b []byte) int {
		n := 27 + int(b[26])
		for _, v := range b[27:n] {
			n += int(v)
		}
		return n
	}
	v, o := firstPageLength(vorbis), firstPageLength(opus)
	// Both streams begin before either ends, so their durations overlap.
	b := append(bytes.Clone(vorbis[:v]), opus[:o]...)
	b = append(b, vorbis[v:]...)
	b = append(b, opus[o:]...)
	d, err := parseAudio(bytes.NewReader(b), int64(len(b)), "ogg", 1)
	if err != nil {
		t.Fatal(err)
	}
	if d.Media.Duration != .25 || len(d.Media.Streams) != 2 {
		t.Fatalf("multiplexed details = %+v", d.Media)
	}
	if d.Media.Streams[0].SampleRate != 44100 || d.Media.Streams[1].SampleRate != 48000 || d.Media.Streams[0].Duration != .25 || d.Media.Streams[1].Duration != .25 {
		t.Fatalf("stream clocks = %+v", d.Media.Streams)
	}
}

func TestAudioLargeBoundedReads(t *testing.T) {
	for _, tc := range []struct{ name, format string }{
		{"tone.mp3", "mp3"}, {"tone.flac", "flac"}, {"tone.wav", "wav"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := audioFixture(t, tc.name)
			r := &audioSparseFile{size: 1 << 30, prefix: b}
			if tc.format == "wav" {
				// Expand the existing data chunk; all added PCM samples are zero.
				i := bytes.Index(b, []byte("data"))
				if i < 0 {
					t.Fatal("missing data chunk")
				}
				binary.LittleEndian.PutUint32(b[4:], uint32(r.size-8))
				binary.LittleEndian.PutUint32(b[i+4:], uint32(r.size-int64(i)-8))
			}
			d, err := parseAudio(r, r.size, tc.format, 1)
			if err != nil {
				t.Fatal(err)
			}
			if d.Status != protocol.FileDetailsReady || d.Media.Streams[0].SampleRate == 0 {
				t.Fatalf("details = %+v", d)
			}
			if r.readBytes > 1024 {
				t.Fatalf("metadata read %d bytes for a 1 GiB file", r.readBytes)
			}
		})
	}
}

func TestAudioMPEGVersions(t *testing.T) {
	for _, tc := range []struct {
		header         [4]byte
		rate, channels int
		bitrate        int64
		samples        int
	}{
		{[4]byte{0xff, 0xfb, 0x90, 0}, 44100, 2, 128000, 1152},
		{[4]byte{0xff, 0xfb, 0x90, 0xc0}, 44100, 1, 128000, 1152},
		{[4]byte{0xff, 0xf3, 0x80, 0xc0}, 22050, 1, 64000, 576},
		{[4]byte{0xff, 0xe3, 0x80, 0xc0}, 11025, 1, 64000, 576},
	} {
		f, err := audioMPEGHeader(tc.header[:])
		if err != nil {
			t.Fatal(err)
		}
		if f.SampleRate != tc.rate || f.Channels != tc.channels || f.BitRate != tc.bitrate || f.samples != tc.samples {
			t.Fatalf("header %x = %+v", tc.header, f)
		}
		// Two complete frames without Xing exercise exact bounded frame counting.
		b := make([]byte, f.length*2)
		copy(b, tc.header[:])
		copy(b[f.length:], tc.header[:])
		d, err := parseAudio(bytes.NewReader(b), int64(len(b)), "mp3", 1)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(d.Media.Duration-float64(tc.samples*2)/float64(tc.rate)) > 1e-8 {
			t.Fatalf("counted duration = %v", d.Media.Duration)
		}
	}
}

func TestAudioInvalidMetadata(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func([]byte)
	}{
		{"tone.flac", func(b []byte) { clear(b[18:21]) }},                    // Zero sample rate.
		{"tone.flac", func(b []byte) { b[7] = 33 }},                          // Incorrect STREAMINFO length.
		{"tone.aac", func(b []byte) { b[2] |= 0x3c }},                        // Reserved sampling frequency.
		{"tone.aac", func(b []byte) { b[3] &^= 3; b[4] = 0; b[5] &^= 0xe0 }}, // Zero frame length.
		{"tone.wav", func(b []byte) { binary.LittleEndian.PutUint32(b[4:], ^uint32(0)) }},
		{"tone.opus", func(b []byte) { b[bytes.LastIndex(b, []byte("OggS"))+14] ^= 1 }}, // Different serial.
		{"tone.ogg", func(b []byte) {
			i := bytes.LastIndex(b, []byte("OggS"))
			binary.LittleEndian.PutUint64(b[i+6:], ^uint64(0))
		}}, // Unset granule.
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := audioFixture(t, tc.name)
			format, _ := audioSignature(b)
			tc.mutate(b)
			if _, err := parseAudio(bytes.NewReader(b), int64(len(b)), format, 1); err == nil {
				t.Fatal("accepted invalid audio metadata")
			}
		})
	}
}

func TestAudioWAVExtensible(t *testing.T) {
	// WAVE_FORMAT_EXTENSIBLE, stereo 24-bit PCM, exactly 48000 sample frames.
	b := make([]byte, 68+48000*6)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 40)
	f := b[20:60]
	binary.LittleEndian.PutUint16(f, 0xfffe)
	binary.LittleEndian.PutUint16(f[2:], 2)
	binary.LittleEndian.PutUint32(f[4:], 48000)
	binary.LittleEndian.PutUint32(f[8:], 48000*6)
	binary.LittleEndian.PutUint16(f[12:], 6)
	binary.LittleEndian.PutUint16(f[14:], 24)
	binary.LittleEndian.PutUint16(f[16:], 22)
	binary.LittleEndian.PutUint16(f[18:], 24)
	binary.LittleEndian.PutUint32(f[20:], 3)
	copy(f[24:], []byte{1, 0, 0, 0, 0, 0, 0x10, 0, 0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71})
	copy(b[60:], "data")
	binary.LittleEndian.PutUint32(b[64:], 48000*6)
	d, err := parseAudio(bytes.NewReader(b), int64(len(b)), "wav", 1)
	if err != nil {
		t.Fatal(err)
	}
	s := d.Media.Streams[0]
	if s.Codec != "pcm" || s.Channels != 2 || s.SampleRate != 48000 || s.BitDepth != 24 || s.Duration != 1 || s.BitRate != 2304000 {
		t.Fatalf("extensible WAV = %+v", s)
	}
}

func TestAudioWAVManyChunks(t *testing.T) {
	const chunks = 9000
	original := audioFixture(t, "tone.wav")
	b := bytes.Clone(original[:12])
	for range chunks {
		b = append(b, []byte("JUNK\x00\x00\x00\x00")...)
	}
	b = append(b, original[12:]...)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	r := &audioCountingReader{ReaderAt: bytes.NewReader(b)}
	d, err := parseAudio(r, int64(len(b)), "wav", 1)
	if err != nil {
		t.Fatal(err)
	}
	s := d.Media.Streams[0]
	if s.Codec != "pcm" || s.Channels != 1 || s.SampleRate != 44100 || s.BitDepth != 16 || s.Duration != .25 || s.BitRate != 705600 || d.Media.Duration != s.Duration || d.Media.BitRate != s.BitRate {
		t.Fatalf("WAV with %d empty chunks = %+v", chunks, d)
	}
	if r.bytes > chunks*8+128 || r.largest > 40 {
		t.Fatalf("WAV read %d bytes, largest %d; expected chunk headers without audio payload", r.bytes, r.largest)
	}
}

func TestAudioWAVMalformedChunks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		chunk []byte
	}{
		{"truncated header", []byte("JUNK\x00\x00\x00")},
		{"oversized payload", []byte("JUNK\xff\xff\xff\xff")},
		{"missing padding", []byte("JUNK\x01\x00\x00\x00x")},
		{"empty format", []byte("fmt \x00\x00\x00\x00")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := append(audioFixture(t, "tone.wav"), tc.chunk...)
			binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
			r := &audioCountingReader{ReaderAt: bytes.NewReader(b)}
			if _, err := parseAudio(r, int64(len(b)), "wav", 1); err == nil {
				t.Fatal("accepted malformed WAV chunk")
			}
			if r.bytes > 128 || r.largest > 40 {
				t.Fatalf("malformed chunk read %d bytes, largest %d", r.bytes, r.largest)
			}
		})
	}
}
