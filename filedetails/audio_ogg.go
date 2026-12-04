package filedetails

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type audioOggStream struct {
	index   int
	preSkip uint16
	bytes   int64
	nextSeq uint32
}

func audioOggIdentification(p []byte) (protocol.FileMediaStream, uint16, error) {
	s := protocol.FileMediaStream{Kind: protocol.FileKindAudio}
	var preSkip uint16
	switch {
	case bytes.HasPrefix(p, []byte("\x01vorbis")):
		if len(p) != 30 || binary.LittleEndian.Uint32(p[7:]) != 0 || p[11] == 0 || p[29]&1 == 0 { // File validation: Vorbis identification version and framing bit.
			return s, 0, fmt.Errorf("invalid Vorbis identification header")
		}
		s.Codec, s.Channels, s.SampleRate = "vorbis", int(p[11]), int(binary.LittleEndian.Uint32(p[12:]))
	case bytes.HasPrefix(p, []byte("OpusHead")):
		if len(p) < 19 || p[8] > 15 || p[9] == 0 || (p[18] == 0 && p[9] > 2) || (p[18] != 0 && len(p) < 21+int(p[9])) { // File validation: Opus version, channels and mapping length.
			return s, 0, fmt.Errorf("invalid Opus identification header")
		}
		s.Codec, s.Channels, s.SampleRate = "opus", int(p[9]), 48000
		preSkip = binary.LittleEndian.Uint16(p[10:])
	default:
		return s, 0, fmt.Errorf("unsupported Ogg audio codec")
	}
	if s.SampleRate <= 0 { // File validation: granule conversion requires a sample rate.
		return s, 0, fmt.Errorf("invalid Ogg sample rate: must be positive")
	}
	return s, preSkip, nil
}

func audioOgg(r io.ReaderAt, size int64) (*protocol.FileMediaDetails, error) {
	media := &protocol.FileMediaDetails{}
	active := make(map[uint32]*audioOggStream)
	var chainDuration float64
	for off := int64(0); off < size; {
		h, err := ReadBytes(r, size, off, 27)
		if err != nil {
			return nil, err
		}
		if string(h[:4]) != "OggS" || h[4] != 0 || h[5]&^byte(7) != 0 { // File validation: fixed Ogg page header and flags.
			return nil, fmt.Errorf("invalid Ogg page header")
		}
		segments, err := ReadBytes(r, size, off+27, int64(h[26]))
		if err != nil {
			return nil, err
		}
		var payload, packetLength int64
		complete := false
		for _, v := range segments {
			payload += int64(v)
			if !complete {
				packetLength += int64(v)
				complete = v < 255
			}
		}
		headerLength := 27 + int64(len(segments))
		if payload > size-off-headerLength { // File validation: skipped page payloads must exist.
			return nil, fmt.Errorf("truncated Ogg page")
		}
		serial := binary.LittleEndian.Uint32(h[14:])
		seq := binary.LittleEndian.Uint32(h[18:])
		stream := active[serial]
		if h[5]&2 != 0 {
			if stream != nil || h[5]&1 != 0 || seq != 0 || !complete { // File validation: a logical stream starts with a complete identification packet.
				return nil, fmt.Errorf("invalid Ogg identification page")
			}
			p, err := ReadBytes(r, size, off+headerLength, packetLength)
			if err != nil {
				return nil, err
			}
			s, preSkip, err := audioOggIdentification(p)
			if err != nil {
				return nil, err
			}
			stream = &audioOggStream{index: len(media.Streams), preSkip: preSkip}
			media.Streams = append(media.Streams, s)
			active[serial] = stream
		}
		if stream == nil || seq != stream.nextSeq { // File validation: every page belongs to an open stream in sequence.
			return nil, fmt.Errorf("invalid Ogg stream serial or page sequence")
		}
		stream.nextSeq++
		stream.bytes += headerLength + payload
		if h[5]&4 != 0 {
			granule := binary.LittleEndian.Uint64(h[6:])
			if granule < uint64(stream.preSkip) || granule > uint64(1<<63-1) { // File validation: unset or negative granules are not durations.
				return nil, fmt.Errorf("invalid Ogg final granule")
			}
			s := &media.Streams[stream.index]
			s.Duration = float64(granule-uint64(stream.preSkip)) / float64(s.SampleRate)
			if s.Duration > 0 {
				s.BitRate = int64(float64(stream.bytes) * 8 / s.Duration)
			}
			// Multiplexed streams share a timeline; sequential chains add timelines.
			chainDuration = max(chainDuration, s.Duration)
			delete(active, serial)
			if len(active) == 0 {
				media.Duration += chainDuration
				chainDuration = 0
			}
		}
		off += headerLength + payload
	}
	if len(active) != 0 || len(media.Streams) == 0 { // File validation: each logical stream needs an end-of-stream page.
		return nil, fmt.Errorf("missing Ogg end-of-stream page")
	}
	if media.Duration > 0 {
		media.BitRate = int64(float64(size) * 8 / media.Duration)
	}
	return media, nil
}
