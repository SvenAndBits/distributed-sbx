package filedetails

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func audioSignature(b []byte) (string, string) {
	switch {
	case bytes.HasPrefix(b, []byte("fLaC")):
		return "flac", "audio/flac"
	case bytes.HasPrefix(b, []byte("OggS")):
		return "ogg", "audio/ogg"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WAVE":
		return "wav", "audio/wav"
	case bytes.HasPrefix(b, []byte("ID3")):
		return "mp3", "audio/mpeg"
	case len(b) >= 7 && b[0] == 0xff && b[1]&0xf6 == 0xf0:
		return "aac", "audio/aac"
	case len(b) >= 4:
		if _, err := audioMPEGHeader(b); err == nil {
			return "mp3", "audio/mpeg"
		}
	}
	return "", ""
}

// parseAudio reads metadata at any size; capBytes limits whole-file previews only.
func parseAudio(r io.ReaderAt, size int64, format string, _ int64) (protocol.FileDetails, error) {
	var s protocol.FileMediaStream
	var media *protocol.FileMediaDetails
	var err error
	var mime string
	switch format {
	case "mp3":
		s, err = audioMP3(r, size)
		mime = "audio/mpeg"
	case "flac":
		s, err = audioFLAC(r, size)
		mime = "audio/flac"
	case "ogg":
		media, err = audioOgg(r, size)
		mime = "audio/ogg"
	case "wav":
		s, err = audioWAV(r, size)
		mime = "audio/wav"
	case "aac":
		s, err = audioAAC(r, size)
		mime = "audio/aac"
	default:
		err = fmt.Errorf("unsupported audio format %q", format)
	}
	if err != nil {
		return protocol.FileDetails{}, fmt.Errorf("parse %s details: %w", format, err)
	}
	s.Kind = protocol.FileKindAudio
	if media == nil {
		media = &protocol.FileMediaDetails{Duration: s.Duration, BitRate: s.BitRate, Streams: []protocol.FileMediaStream{s}}
	}
	return protocol.FileDetails{
		Kind: protocol.FileKindAudio, Status: protocol.FileDetailsReady, Format: format, MIMEType: mime,
		Media: media,
	}, nil
}

func audioFLAC(r io.ReaderAt, size int64) (protocol.FileMediaStream, error) {
	b, err := ReadBytes(r, size, 0, 42)
	if err != nil {
		return protocol.FileMediaStream{}, err
	}
	// File validation: STREAMINFO must be the first block and exactly 34 bytes.
	if string(b[:4]) != "fLaC" || b[4]&0x7f != 0 || b[5] != 0 || b[6] != 0 || b[7] != 34 {
		return protocol.FileMediaStream{}, fmt.Errorf("invalid FLAC STREAMINFO")
	}
	v := binary.BigEndian.Uint64(b[18:26])
	s := protocol.FileMediaStream{Codec: "flac", SampleRate: int(v >> 44), Channels: int(v>>41&7) + 1, BitDepth: int(v>>36&31) + 1}
	if s.SampleRate == 0 { // File validation: division requires a declared sample rate.
		return s, fmt.Errorf("FLAC sample rate must be positive")
	}
	s.Duration = float64(v&0xfffffffff) / float64(s.SampleRate)
	if s.Duration > 0 { // A zero sample count means duration is not declared.
		s.BitRate = int64(float64(size) * 8 / s.Duration)
	}
	return s, nil
}

func audioWAV(r io.ReaderAt, size int64) (protocol.FileMediaStream, error) {
	b, err := ReadBytes(r, size, 0, 12)
	if err != nil {
		return protocol.FileMediaStream{}, err
	}
	if string(b[:4]) != "RIFF" || string(b[8:]) != "WAVE" { // File validation.
		return protocol.FileMediaStream{}, fmt.Errorf("invalid WAV signature")
	}
	end := int64(binary.LittleEndian.Uint32(b[4:8])) + 8
	if end > size || end < 12 { // File validation: RIFF chunks cannot extend past the file.
		return protocol.FileMediaStream{}, fmt.Errorf("invalid WAV RIFF size")
	}
	var s protocol.FileMediaStream
	var data int64
	var byteRate uint32
	foundData := false
	// Every chunk consumes its eight-byte header, even with an empty payload.
	for off := int64(12); off < end; {
		h, err := ReadBytes(r, end, off, 8)
		if err != nil {
			return s, err
		}
		n := int64(binary.LittleEndian.Uint32(h[4:]))
		off += 8
		if n+n%2 > end-off { // File validation: payload and required padding must fit the RIFF container.
			return s, fmt.Errorf("WAV chunk exceeds RIFF size")
		}
		switch string(h[:4]) {
		case "fmt ":
			if n < 16 { // File validation: mandatory WAVEFORMAT fields.
				return s, fmt.Errorf("WAV fmt chunk is too short")
			}
			f, err := ReadBytes(r, end, off, min(n, 40))
			if err != nil {
				return s, err
			}
			codec := binary.LittleEndian.Uint16(f)
			if codec == 0xfffe { // WAVE_FORMAT_EXTENSIBLE stores its codec in the subtype GUID.
				if len(f) < 40 || binary.LittleEndian.Uint16(f[16:]) < 22 || !bytes.Equal(f[26:40], []byte{0, 0, 0, 0, 0x10, 0, 0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}) {
					return s, fmt.Errorf("invalid WAV extensible format")
				}
				codec = binary.LittleEndian.Uint16(f[24:])
			}
			s.Codec = fmt.Sprintf("wav-0x%04x", codec)
			switch codec {
			case 1:
				s.Codec = "pcm"
			case 3:
				s.Codec = "pcm-float"
			case 6:
				s.Codec = "alaw"
			case 7:
				s.Codec = "mulaw"
			case 0x55:
				s.Codec = "mp3"
			}
			s.Channels = int(binary.LittleEndian.Uint16(f[2:]))
			s.SampleRate = int(binary.LittleEndian.Uint32(f[4:]))
			byteRate = binary.LittleEndian.Uint32(f[8:])
			s.BitDepth = int(binary.LittleEndian.Uint16(f[14:]))
		case "data":
			data += n
			foundData = true
		}
		off += n + n%2
	}
	if s.Codec == "" || s.SampleRate == 0 || s.Channels == 0 || byteRate == 0 || !foundData { // File validation: required format and data chunks.
		return s, fmt.Errorf("WAV requires valid fmt and data chunks")
	}
	s.BitRate = int64(byteRate) * 8
	// Compressed WAV byte rates need not imply an exact decoded sample count.
	if s.Codec == "pcm" || s.Codec == "pcm-float" || s.Codec == "alaw" || s.Codec == "mulaw" {
		s.Duration = float64(data) / float64(byteRate)
	}
	return s, nil
}
