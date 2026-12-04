package filedetails

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestParseLegacyQuickTimeDispatch(t *testing.T) {
	t.Parallel()
	fixture := isoFixture(t, "av.mov")
	var moov []byte
	for offset := 0; offset < len(fixture); {
		if len(fixture)-offset < 8 {
			t.Fatal("fixture has an incomplete box header")
		}
		size := int(binary.BigEndian.Uint32(fixture[offset:]))
		if size < 8 || size > len(fixture)-offset {
			t.Fatalf("fixture has invalid box size %d", size)
		}
		if string(fixture[offset+4:offset+8]) == "moov" {
			moov = fixture[offset : offset+size]
		}
		offset += size
	}
	if moov == nil {
		t.Fatal("fixture has no movie metadata")
	}
	for _, leading := range []string{"wide", "free", "skip", "mdat"} {
		t.Run(leading, func(t *testing.T) {
			// Preserve real track metadata, with a large payload before moov.
			// Metadata reads must not depend on the payload's size or contents.
			data := isoTestBox("mdat", make([]byte, 2*MaxReadSize))
			if leading != "mdat" {
				data = append(isoTestBox(leading, nil), data...)
			}
			data = append(data, moov...)
			r := &isoCountReader{ReaderAt: bytes.NewReader(data)}
			d, err := Parse(r, int64(len(data)), "misleading.bin", 1)
			if err != nil {
				t.Fatal(err)
			}
			if d.Kind != protocol.FileKindVideo || d.Format != "mov" || d.Media == nil || len(d.Media.Streams) != 2 {
				t.Fatalf("legacy QuickTime: %+v", d)
			}
			if r.read >= MaxReadSize {
				t.Fatalf("read %d bytes of media payload while finding movie metadata", r.read)
			}
		})
	}
}

func TestParseContainerDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path, format string
		kind         protocol.FileKind
	}{
		{"iso/av.mp4", "mp4", protocol.FileKindVideo},
		{"iso/av.mov", "mov", protocol.FileKindVideo},
		{"iso/tone.m4a", "m4a", protocol.FileKindAudio},
		{"iso/red10.avif", "avif", protocol.FileKindImage},
		{"iso/blue-exif.heic", "heic", protocol.FileKindImage},
		{"matroska/vp9-opus.webm", "webm", protocol.FileKindVideo},
		{"matroska/h264-flac.mkv", "mkv", protocol.FileKindVideo},
		{"audio/tone.mp3", "mp3", protocol.FileKindAudio},
		{"audio/tone.flac", "flac", protocol.FileKindAudio},
		{"audio/tone.ogg", "ogg", protocol.FileKindAudio},
		{"audio/tone.opus", "ogg", protocol.FileKindAudio},
		{"audio/tone.wav", "wav", protocol.FileKindAudio},
		{"audio/tone.aac", "aac", protocol.FileKindAudio},
		{"archive/lzma2.7z", "7z", protocol.FileKindArchive},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			b, err := os.ReadFile(filepath.Join("testdata", tc.path))
			if err != nil {
				t.Fatal(err)
			}
			d, err := Parse(bytes.NewReader(b), int64(len(b)), "misleading.txt", DefaultCapBytes)
			if err != nil {
				t.Fatal(err)
			}
			if d.Kind != tc.kind || d.Format != tc.format || d.Status != protocol.FileDetailsReady {
				t.Fatalf("details = %+v; want %s %s ready", d, tc.kind, tc.format)
			}
		})
	}
}

func TestArchiveSignature(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		b    []byte
		want string
	}{
		{[]byte("PK\x03\x04"), "zip"},
		{[]byte("PK\x05\x06"), "zip"},
		{[]byte("PK\x06\x06"), "zip"},
		{[]byte("PK\x07\x08"), "zip"},
		{[]byte("7z\xbc\xaf\x27\x1c"), "7z"},
		{[]byte("Rar!\x1a\x07\x00"), "rar"},
		{[]byte("Rar!\x1a\x07\x01\x00"), "rar"},
		{[]byte("\x1f\x8b\x08"), "tar.gz"},
		{make([]byte, 512), "tar"},
		{bytes.Repeat([]byte{'a'}, 512), ""},
		{[]byte("source code.zip"), ""},
	} {
		if got := archiveSignature(tc.b); got != tc.want {
			t.Errorf("signature %x = %q, want %q", tc.b[:min(len(tc.b), 8)], got, tc.want)
		}
	}
}
