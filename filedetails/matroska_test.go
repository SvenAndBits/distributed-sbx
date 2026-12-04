package filedetails

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// These fixtures contain real encoded frames and audio, generated with FFmpeg:
// color + sine, 0.2 seconds, no source media. VP9/Opus: 64x48/25fps/48kHz/stereo;
// H.264/FLAC: 80x64/30fps/44.1kHz/mono; audio-only Opus: 48kHz/mono.
// FFmpeg/ffprobe is not needed to run these tests.
func TestMatroskaFixtures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		format   string
		kind     protocol.FileKind
		duration float64
		streams  []protocol.FileMediaStream
	}{
		{"vp9-opus.webm", "webm", protocol.FileKindVideo, 0.208, []protocol.FileMediaStream{
			{Kind: protocol.FileKindVideo, Codec: "vp9", Width: 64, Height: 48, FrameRate: 25},
			{Kind: protocol.FileKindAudio, Codec: "opus", SampleRate: 48000, Channels: 2, BitDepth: 16},
		}},
		{"h264-flac.mkv", "mkv", protocol.FileKindVideo, 0.2, []protocol.FileMediaStream{
			{Kind: protocol.FileKindVideo, Codec: "h264", Width: 80, Height: 64, FrameRate: 1e9 / 33333333},
			{Kind: protocol.FileKindAudio, Codec: "flac", SampleRate: 44100, Channels: 1, BitDepth: 16},
		}},
		{"opus.webm", "webm", protocol.FileKindAudio, 0.208, []protocol.FileMediaStream{
			{Kind: protocol.FileKindAudio, Codec: "opus", SampleRate: 48000, Channels: 1, BitDepth: 16},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", "matroska", tc.name))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			stat, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			d, err := parseMatroska(f, stat.Size(), "misleading.bin", 1)
			if err != nil {
				t.Fatal(err)
			}
			mime := string(tc.kind) + "/webm"
			if tc.format == "mkv" {
				mime = string(tc.kind) + "/x-matroska"
			}
			if d.Format != tc.format || d.MIMEType != mime || d.Kind != tc.kind || d.Status != protocol.FileDetailsReady || d.Media == nil {
				t.Fatalf("unexpected details: %+v", d)
			}
			if math.Abs(d.Media.Duration-tc.duration) > 1e-9 {
				t.Fatalf("duration %g, want %g", d.Media.Duration, tc.duration)
			}
			wantBitRate := int64(float64(stat.Size()) * 8 / tc.duration)
			if d.Media.BitRate != wantBitRate {
				t.Fatalf("bitrate %d, want %d", d.Media.BitRate, wantBitRate)
			}
			for i := range tc.streams {
				tc.streams[i].Duration = tc.duration
			}
			if !reflect.DeepEqual(d.Media.Streams, tc.streams) {
				t.Fatalf("streams %+v, want %+v", d.Media.Streams, tc.streams)
			}
		})
	}
}

func matroskaTestElement(id uint64, data ...[]byte) []byte {
	var payload []byte
	for _, b := range data {
		payload = append(payload, b...)
	}
	var idBytes [8]byte
	binary.BigEndian.PutUint64(idBytes[:], id)
	first := 0
	for idBytes[first] == 0 {
		first++
	}
	result := append([]byte{}, idBytes[first:]...)
	return append(append(result, matroskaTestSize(uint64(len(payload)))...), payload...)
}

func matroskaTestSize(size uint64) []byte {
	n := 1
	for size >= uint64(1)<<(7*n)-1 {
		n++
	}
	b := make([]byte, n)
	for i := n - 1; i >= 0; i-- {
		b[i] = byte(size)
		size >>= 8
	}
	b[0] |= 1 << (8 - n)
	return b
}

func matroskaTestHeader() []byte {
	return matroskaTestElement(matroskaEBML, matroskaTestElement(0x4282, []byte("webm")))
}

func matroskaTestTrack() []byte {
	return matroskaTestElement(matroskaTracks, matroskaTestElement(0xae,
		matroskaTestElement(0x83, []byte{2}), matroskaTestElement(0x86, []byte("A_OPUS")),
		matroskaTestElement(0xe1)))
}

func TestMatroskaUnknownSizesAndDefaults(t *testing.T) {
	// Unknown Segment and Cluster sizes occur in streaming/live Matroska. The
	// next Segment-level element terminates the unknown-size Cluster.
	data := append(matroskaTestHeader(), 0x18, 0x53, 0x80, 0x67, 0xff)
	data = append(data, 0x1f, 0x43, 0xb6, 0x75, 0xff)
	data = append(data, matroskaTestElement(0xa3, []byte{1, 2, 3})...)
	data = append(data, matroskaTestTrack()...)
	d, err := parseMatroska(bytes.NewReader(data), int64(len(data)), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []protocol.FileMediaStream{{Kind: protocol.FileKindAudio, Codec: "opus", Channels: 1, SampleRate: 8000}}
	if !reflect.DeepEqual(d.Media.Streams, want) || d.Media.Duration != 0 || d.Media.BitRate != 0 {
		t.Fatalf("unexpected defaults: %+v", d.Media)
	}
	encoded, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(`"bitRate"`)) {
		t.Fatalf("bitrate without duration must be omitted: %s", encoded)
	}
}

func TestMatroskaTimeScaleAndLegacyFrameRate(t *testing.T) {
	var duration, fps, rate [4]byte
	binary.BigEndian.PutUint32(duration[:], math.Float32bits(2500))
	binary.BigEndian.PutUint32(fps[:], math.Float32bits(24))
	binary.BigEndian.PutUint32(rate[:], math.Float32bits(96000))
	info := matroskaTestElement(matroskaInfo,
		matroskaTestElement(0x4489, duration[:]),
		matroskaTestElement(0x2ad7b1, []byte{0x1e, 0x84, 0x80})) // 2,000,000 ns
	tracks := matroskaTestElement(matroskaTracks,
		matroskaTestElement(0xae, matroskaTestElement(0x83, []byte{1}),
			matroskaTestElement(0x86, []byte("V_CUSTOM")),
			matroskaTestElement(0xe0, matroskaTestElement(0x2383e3, fps[:]))),
		matroskaTestElement(0xae, matroskaTestElement(0x83, []byte{2}),
			matroskaTestElement(0x86, []byte("A_FLAC")),
			matroskaTestElement(0xe1, matroskaTestElement(0x78b5, rate[:]),
				matroskaTestElement(0xb5, []byte{0x46, 0x3b, 0x80, 0}))),
		// Subtitle tracks are not misreported as audio or video.
		matroskaTestElement(0xae, matroskaTestElement(0x83, []byte{17})))
	data := append(matroskaTestHeader(), matroskaTestElement(matroskaSegment, tracks, info)...)
	d, err := parseMatroska(bytes.NewReader(data), int64(len(data)), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if d.Media.Duration != 5 || len(d.Media.Streams) != 2 || d.Media.Streams[0].Codec != "v_custom" || d.Media.Streams[0].FrameRate != 24 || d.Media.Streams[1].SampleRate != 96000 {
		t.Fatalf("unexpected metadata: %+v", d.Media)
	}
}

type matroskaTestReader struct {
	r            io.ReaderAt
	start, end   int64
	bytes, calls int64
}

func (r *matroskaTestReader) ReadAt(b []byte, offset int64) (int, error) {
	if offset < r.end && offset+int64(len(b)) > r.start {
		return 0, io.ErrUnexpectedEOF
	}
	r.calls++
	r.bytes += int64(len(b))
	return r.r.ReadAt(b, offset)
}

func TestMatroskaSkipsLargeMedia(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "large-*.webm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	const payloadSize = 100 << 20
	prefix := append(matroskaTestHeader(), 0x18, 0x53, 0x80, 0x67, 0xff)
	prefix = append(prefix, 0x1f, 0x43, 0xb6, 0x75)
	prefix = append(prefix, matroskaTestSize(payloadSize)...)
	if _, err := f.Write(prefix); err != nil {
		t.Fatal(err)
	}
	end := int64(len(prefix)) + payloadSize
	if _, err := f.Seek(end, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		duration float64 // Matroska default timestamp units, milliseconds.
		wantErr  string
	}{
		{"zero duration", 0, ""},
		{"known duration", 500, ""},
		{"integer overflow", 1e-9, "matroska bitrate overflow"},
		{"nonfinite bitrate", 1e-300, "matroska bitrate overflow"},
		{"duration underflow", math.SmallestNonzeroFloat64, "matroska duration overflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var duration [8]byte
			binary.BigEndian.PutUint64(duration[:], math.Float64bits(tc.duration))
			suffix := append(matroskaTestTrack(), matroskaTestElement(matroskaInfo,
				matroskaTestElement(0x4489, duration[:]))...)
			if _, err := f.WriteAt(suffix, end); err != nil {
				t.Fatal(err)
			}
			size := end + int64(len(suffix))
			r := &matroskaTestReader{r: f, start: int64(len(prefix)), end: end}
			d, err := parseMatroska(r, size, "", 1)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("error %v, want %s", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				var wantBitRate int64
				if tc.duration > 0 {
					wantBitRate = int64(float64(size) * 8 / (tc.duration / 1000))
				}
				if len(d.Media.Streams) != 1 || d.Media.BitRate != wantBitRate || d.Media.Streams[0].BitRate != 0 {
					t.Fatalf("unexpected media: %+v", d.Media)
				}
			}
			if r.bytes > 512 {
				t.Fatalf("bytes read %d exceeds header budget", r.bytes)
			}
		})
	}
}

func TestMatroskaRejectsMalformed(t *testing.T) {
	var nan [8]byte
	binary.BigEndian.PutUint64(nan[:], math.Float64bits(math.NaN()))
	var inf [8]byte
	binary.BigEndian.PutUint64(inf[:], math.Float64bits(math.Inf(1)))
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"invalid vint", []byte{0}},
		{"truncated header", []byte{0x1a, 0x45, 0xdf, 0xa3}},
		{"oversized header", []byte{0x1a, 0x45, 0xdf, 0xa3, 0xfe}},
		{"unknown header size", []byte{0x1a, 0x45, 0xdf, 0xa3, 0xff}},
		{"other EBML", matroskaTestElement(matroskaEBML, matroskaTestElement(0x4282, []byte("other")))},
		{"missing segment", matroskaTestHeader()},
		{"child exceeds segment", append(matroskaTestHeader(), matroskaTestElement(matroskaSegment, []byte{0xec, 0xfe})...)},
		{"unknown scalar size", append(matroskaTestHeader(), matroskaTestElement(matroskaSegment, []byte{0xec, 0xff})...)},
		{"NaN duration", append(matroskaTestHeader(), matroskaTestElement(matroskaSegment,
			matroskaTestElement(matroskaInfo, matroskaTestElement(0x4489, nan[:])))...)},
		{"infinite duration", append(matroskaTestHeader(), matroskaTestElement(matroskaSegment,
			matroskaTestElement(matroskaInfo, matroskaTestElement(0x4489, inf[:])))...)},
		{"zero timestamp scale", append(matroskaTestHeader(), matroskaTestElement(matroskaSegment,
			matroskaTestElement(matroskaInfo, matroskaTestElement(0x2ad7b1, []byte{0})))...)},
		{"invalid float size", append(matroskaTestHeader(), matroskaTestElement(matroskaSegment,
			matroskaTestElement(matroskaInfo, matroskaTestElement(0x4489, []byte{1})))...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseMatroska(bytes.NewReader(tc.data), int64(len(tc.data)), "", 1); err == nil {
				t.Fatal("accepted malformed Matroska")
			}
		})
	}
}
