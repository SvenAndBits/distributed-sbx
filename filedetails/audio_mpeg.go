package filedetails

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type audioMPEGFrame struct {
	protocol.FileMediaStream
	length, samples, version int
	crc                      bool
}

func audioMPEGHeader(b []byte) (audioMPEGFrame, error) {
	var f audioMPEGFrame
	// File validation: require Layer III and reject reserved version, bitrate and sample rate indices.
	if len(b) < 4 || b[0] != 0xff || b[1]&0xe0 != 0xe0 || b[1]>>3&3 == 1 || b[1]>>1&3 != 1 || b[2]>>4 == 0 || b[2]>>4 == 15 || b[2]>>2&3 == 3 {
		return f, fmt.Errorf("invalid MPEG audio frame header")
	}
	f.version = int(b[1] >> 3 & 3)
	f.crc = b[1]&1 == 0
	rates := [3]int{44100, 48000, 32000}
	f.SampleRate = rates[b[2]>>2&3]
	switch f.version {
	case 2:
		f.SampleRate /= 2
	case 0:
		f.SampleRate /= 4
	}
	index := b[2] >> 4
	var kbps int
	if f.version == 3 {
		kbps = [14]int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}[index-1]
	} else {
		kbps = [14]int{8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}[index-1]
	}
	f.BitRate = int64(kbps * 1000)
	f.Channels = 2
	if b[3]>>6 == 3 {
		f.Channels = 1
	}
	f.Codec = "mp3"
	padding := int(b[2] >> 1 & 1)
	f.samples = 1152
	f.length = 144*kbps*1000/f.SampleRate + padding
	if f.version != 3 {
		f.samples = 576
		f.length = 72*kbps*1000/f.SampleRate + padding
	}
	return f, nil
}

func audioSkipID3(r io.ReaderAt, size int64) (int64, error) {
	b, err := ReadBytes(r, size, 0, min(size, 10))
	if err != nil {
		return 0, err
	}
	if !bytes.HasPrefix(b, []byte("ID3")) {
		return 0, nil
	}
	// File validation: ID3v2.2–2.4 have a 28-bit synchsafe length.
	if len(b) < 10 || b[3] < 2 || b[3] > 4 || b[6]&0x80 != 0 || b[7]&0x80 != 0 || b[8]&0x80 != 0 || b[9]&0x80 != 0 {
		return 0, fmt.Errorf("invalid ID3 header")
	}
	n := int64(b[6])<<21 | int64(b[7])<<14 | int64(b[8])<<7 | int64(b[9])
	n += 10
	if b[3] == 4 && b[5]&0x10 != 0 {
		n += 10
	}
	if n > size { // File validation: do not seek past a truncated tag.
		return 0, fmt.Errorf("ID3 tag exceeds file size")
	}
	return n, nil
}

func audioMP3(r io.ReaderAt, size int64) (protocol.FileMediaStream, error) {
	off, err := audioSkipID3(r, size)
	if err != nil {
		return protocol.FileMediaStream{}, err
	}
	b, err := ReadBytes(r, size, off, 4)
	if err != nil {
		return protocol.FileMediaStream{}, err
	}
	f, err := audioMPEGHeader(b)
	if err != nil {
		return f.FileMediaStream, err
	}
	if int64(f.length) > size-off { // File validation: the first frame must be complete.
		return f.FileMediaStream, fmt.Errorf("truncated MPEG audio frame")
	}
	// Xing's count fields and VBRI's count fields end within the first 54 bytes.
	frame, err := ReadBytes(r, size, off, min(int64(f.length), 54))
	if err != nil {
		return f.FileMediaStream, err
	}
	var frames, streamBytes uint32
	side := 32
	if f.version != 3 {
		side = 17
	}
	if f.Channels == 1 {
		side = 17
		if f.version != 3 {
			side = 9
		}
	}
	x := 4 + side
	if f.crc {
		x += 2
	}
	if x+8 <= len(frame) && (string(frame[x:x+4]) == "Xing" || string(frame[x:x+4]) == "Info") {
		flags := binary.BigEndian.Uint32(frame[x+4:])
		x += 8
		if flags&1 != 0 {
			if x+4 > len(frame) { // File validation: optional Xing fields stay inside the frame.
				return f.FileMediaStream, fmt.Errorf("truncated Xing frame count")
			}
			frames = binary.BigEndian.Uint32(frame[x:])
			x += 4
		}
		if flags&2 != 0 {
			if x+4 > len(frame) {
				return f.FileMediaStream, fmt.Errorf("truncated Xing byte count")
			}
			streamBytes = binary.BigEndian.Uint32(frame[x:])
		}
	} else if len(frame) >= 54 && string(frame[36:40]) == "VBRI" {
		streamBytes = binary.BigEndian.Uint32(frame[46:50])
		frames = binary.BigEndian.Uint32(frame[50:54])
	}
	if frames > 0 {
		f.Duration = float64(frames) * float64(f.samples) / float64(f.SampleRate)
		n := size - off
		if streamBytes > 0 {
			if int64(streamBytes) > n { // File validation: VBR metadata cannot describe bytes outside the file.
				return f.FileMediaStream, fmt.Errorf("MPEG audio byte count exceeds file size")
			}
			n = int64(streamBytes)
		}
		f.BitRate = int64(float64(n) * 8 / f.Duration)
		return f.FileMediaStream, nil
	}
	// Without a VBR count, walk frame headers and seek past encoded payloads.
	end := size - off
	if end >= 128 {
		tag, err := ReadBytes(r, size, size-128, 3)
		if err != nil {
			return f.FileMediaStream, err
		}
		if string(tag) == "TAG" {
			end -= 128
		}
	}
	var samples int64
	for pos := int64(0); pos < end; {
		h, err := ReadBytes(r, off+end, off+pos, 4)
		if err != nil {
			return f.FileMediaStream, err
		}
		next, err := audioMPEGHeader(h)
		if err != nil {
			return f.FileMediaStream, err
		}
		if int64(next.length) > end-pos || next.SampleRate != f.SampleRate { // File validation: complete frames on one sample clock.
			return f.FileMediaStream, fmt.Errorf("invalid MPEG audio frame sequence")
		}
		samples += int64(next.samples)
		pos += int64(next.length)
	}
	f.Duration = float64(samples) / float64(f.SampleRate)
	f.BitRate = int64(float64(end) * 8 / f.Duration)
	return f.FileMediaStream, nil
}

func audioAAC(r io.ReaderAt, size int64) (protocol.FileMediaStream, error) {
	var s protocol.FileMediaStream
	var samples int64
	for pos := int64(0); pos < size; {
		h, err := ReadBytes(r, size, pos, 7)
		if err != nil {
			return s, err
		}
		idx := h[2] >> 2 & 15
		if h[0] != 0xff || h[1]&0xf6 != 0xf0 || idx > 12 { // File validation: ADTS sync, layer and sample index.
			return s, fmt.Errorf("invalid ADTS frame header")
		}
		rate := [13]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}[idx]
		channels := int(h[2]&1)<<2 | int(h[3]>>6)
		if channels == 7 {
			channels = 8
		}
		codec := [4]string{"aac-main", "aac-lc", "aac-ssr", "aac-ltp"}[h[2]>>6]
		if pos == 0 {
			s = protocol.FileMediaStream{Codec: codec, SampleRate: rate, Channels: channels}
		} else if rate != s.SampleRate || channels != s.Channels || codec != s.Codec { // File validation: one ADTS stream has consistent parameters.
			return s, fmt.Errorf("inconsistent ADTS audio parameters")
		}
		n := int(h[3]&3)<<11 | int(h[4])<<3 | int(h[5]>>5)
		header := 7
		if h[1]&1 == 0 {
			header = 9
		}
		if n < header || int64(n) > size-pos { // File validation: frame length includes header and optional CRC.
			return s, fmt.Errorf("invalid ADTS frame length")
		}
		samples += 1024 * int64(1+h[6]&3)
		pos += int64(n)
	}
	if s.Codec == "" { // File validation: an empty file is not an AAC stream.
		return s, fmt.Errorf("missing ADTS audio frame")
	}
	s.Duration = float64(samples) / float64(s.SampleRate)
	s.BitRate = int64(float64(size) * 8 / s.Duration)
	return s, nil
}
