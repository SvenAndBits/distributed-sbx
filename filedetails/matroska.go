package filedetails

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	matroskaEBML    = 0x1a45dfa3
	matroskaSegment = 0x18538067
	matroskaInfo    = 0x1549a966
	matroskaTracks  = 0x1654ae6b
	matroskaCluster = 0x1f43b675
)

type matroskaElement struct {
	id      uint64
	start   int64
	end     int64
	unknown bool
}

type matroskaReader struct {
	r    io.ReaderAt
	size int64
}

// parseMatroska reads container metadata, never frame payloads. name and cap are
// intentionally unused: the EBML DocType identifies the format at any file size.
func parseMatroska(r io.ReaderAt, size int64, _ string, _ int64) (protocol.FileDetails, error) {
	p := matroskaReader{r: r, size: size}
	header, err := p.element(0, size)
	if err != nil {
		return protocol.FileDetails{}, err
	}
	// File integrity: only a sized EBML header can identify this container.
	if header.id != matroskaEBML || header.unknown {
		return protocol.FileDetails{}, fmt.Errorf("invalid Matroska EBML header")
	}
	var docType string
	err = p.children(header, func(e matroskaElement) error {
		if e.id == 0x4282 {
			b, err := p.bytes(e, 32)
			docType = string(b)
			return err
		}
		return nil
	})
	if err != nil {
		return protocol.FileDetails{}, err
	}
	// Format validation: other EBML document types are not Matroska media.
	if docType != "webm" && docType != "matroska" {
		return protocol.FileDetails{}, fmt.Errorf("unsupported EBML document type %q", docType)
	}
	var segment matroskaElement
	for offset := header.end; offset < size; {
		e, err := p.element(offset, size)
		if err != nil {
			return protocol.FileDetails{}, err
		}
		if e.id == matroskaSegment {
			segment = e
			break
		}
		offset = e.end
	}
	// File integrity: metadata must belong to a Segment.
	if segment.id == 0 {
		return protocol.FileDetails{}, fmt.Errorf("matroska segment missing")
	}
	media := &protocol.FileMediaDetails{Streams: []protocol.FileMediaStream{}}
	scale := uint64(1000000) // Matroska default TimestampScale, nanoseconds.
	var duration float64
	for offset := segment.start; offset < segment.end; {
		e, err := p.element(offset, segment.end)
		if err != nil {
			return protocol.FileDetails{}, err
		}
		switch e.id {
		case matroskaInfo:
			err = p.children(e, func(child matroskaElement) error {
				switch child.id {
				case 0x2ad7b1:
					scale, err = p.uint(child)
					// File integrity: a zero scale cannot represent timestamps.
					if err == nil && scale == 0 {
						err = fmt.Errorf("invalid Matroska timestamp scale")
					}
				case 0x4489:
					duration, err = p.float(child)
				}
				return err
			})
		case matroskaTracks:
			err = p.children(e, func(child matroskaElement) error {
				if child.id != 0xae {
					return nil
				}
				stream, err := p.track(child)
				if err == nil && stream.Kind != "" {
					media.Streams = append(media.Streams, stream)
				}
				return err
			})
		case matroskaCluster:
			if e.unknown {
				e.end, err = p.clusterEnd(e)
			}
		}
		if err != nil {
			return protocol.FileDetails{}, err
		}
		offset = e.end
	}
	media.Duration = duration * float64(scale) / 1e9
	// File integrity: a supplied duration must remain finite and positive after scaling.
	if math.IsInf(media.Duration, 0) || math.IsNaN(media.Duration) || (duration > 0 && media.Duration <= 0) {
		return protocol.FileDetails{}, fmt.Errorf("matroska duration overflow")
	}
	// Missing or zero duration cannot establish an overall container bitrate.
	if media.Duration > 0 {
		bitRate := float64(size) * 8 / media.Duration
		// File integrity: validate before converting to the signed wire integer.
		// float64(MaxInt64) rounds up to 2^63, so equality is also out of range.
		if math.IsNaN(bitRate) || math.IsInf(bitRate, 0) || bitRate >= float64(math.MaxInt64) {
			return protocol.FileDetails{}, fmt.Errorf("matroska bitrate overflow")
		}
		media.BitRate = int64(bitRate)
	}
	kind := protocol.FileKindAudio
	for i := range media.Streams {
		media.Streams[i].Duration = media.Duration
		if media.Streams[i].Kind == protocol.FileKindVideo {
			kind = protocol.FileKindVideo
		}
	}
	format, mime := "mkv", string(kind)+"/x-matroska"
	if docType == "webm" {
		format, mime = "webm", string(kind)+"/webm"
	}
	return protocol.FileDetails{Kind: kind, Status: protocol.FileDetailsReady, Format: format, MIMEType: mime, Media: media}, nil
}

func (p matroskaReader) element(offset, end int64) (matroskaElement, error) {
	id, n, _, err := p.vint(offset, end, true)
	if err != nil {
		return matroskaElement{}, err
	}
	length, m, unknown, err := p.vint(offset+n, end, false)
	if err != nil {
		return matroskaElement{}, err
	}
	start := offset + n + m
	// File integrity: sizes must fit within their parent without integer overflow.
	if !unknown && length > uint64(end-start) {
		return matroskaElement{}, fmt.Errorf("matroska element %#x exceeds parent", id)
	}
	if unknown && id != matroskaSegment && id != matroskaCluster {
		// File integrity: only these supported master elements permit unknown sizes.
		return matroskaElement{}, fmt.Errorf("unknown size for Matroska element %#x", id)
	}
	stop := end
	if !unknown {
		stop = start + int64(length)
	}
	return matroskaElement{id: id, start: start, end: stop, unknown: unknown}, nil
}

func (p matroskaReader) vint(offset, end int64, id bool) (uint64, int64, bool, error) {
	b, err := ReadBytes(p.r, end, offset, 1)
	if err != nil {
		return 0, 0, false, err
	}
	n, mask := int64(1), byte(0x80)
	for mask != 0 && b[0]&mask == 0 {
		n++
		mask >>= 1
	}
	// File integrity: EBML IDs use at most four bytes; sizes use at most eight.
	if mask == 0 || (id && n > 4) {
		return 0, 0, false, fmt.Errorf("invalid Matroska variable integer")
	}
	b, err = ReadBytes(p.r, end, offset, n)
	if err != nil {
		return 0, 0, false, err
	}
	v := uint64(b[0] & (mask - 1))
	for _, c := range b[1:] {
		v = v<<8 | uint64(c)
	}
	unknown := v == uint64(1)<<(7*n)-1
	if id {
		v |= uint64(mask) << (8 * (n - 1))
	}
	return v, n, unknown, nil
}

func (p matroskaReader) children(parent matroskaElement, visit func(matroskaElement) error) error {
	for offset := parent.start; offset < parent.end; {
		e, err := p.element(offset, parent.end)
		if err != nil {
			return err
		}
		if err := visit(e); err != nil {
			return err
		}
		offset = e.end
	}
	return nil
}

func (p matroskaReader) clusterEnd(cluster matroskaElement) (int64, error) {
	for offset := cluster.start; offset < cluster.end; {
		e, err := p.element(offset, cluster.end)
		if err != nil {
			return 0, err
		}
		switch e.id {
		case matroskaInfo, matroskaTracks, matroskaCluster, 0x114d9b74, 0x1c53bb6b, 0x1941a469, 0x1043a770, 0x1254c367:
			return offset, nil
		}
		offset = e.end
	}
	return cluster.end, nil
}

func (p matroskaReader) bytes(e matroskaElement, limit int64) ([]byte, error) {
	// File integrity: scalar fields cannot allocate arbitrary payload lengths.
	if e.end-e.start > limit {
		return nil, fmt.Errorf("matroska field %#x exceeds %d bytes", e.id, limit)
	}
	return ReadBytes(p.r, p.size, e.start, e.end-e.start)
}

func (p matroskaReader) uint(e matroskaElement) (uint64, error) {
	b, err := p.bytes(e, 8)
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v, err
}

func (p matroskaReader) float(e matroskaElement) (float64, error) {
	b, err := p.bytes(e, 8)
	if err != nil {
		return 0, err
	}
	var v float64
	switch len(b) {
	case 0:
	case 4:
		v = float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	case 8:
		v = math.Float64frombits(binary.BigEndian.Uint64(b))
	default:
		return 0, fmt.Errorf("invalid Matroska float size %d", len(b))
	}
	// File integrity: negative or nonfinite media values cannot be represented.
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid Matroska float value")
	}
	return v, nil
}

func (p matroskaReader) track(e matroskaElement) (protocol.FileMediaStream, error) {
	var stream protocol.FileMediaStream
	var defaultDuration uint64
	err := p.children(e, func(child matroskaElement) error {
		switch child.id {
		case 0x83:
			v, err := p.uint(child)
			switch v {
			case 1:
				stream.Kind = protocol.FileKindVideo
			case 2:
				stream.Kind = protocol.FileKindAudio
			}
			return err
		case 0x86:
			b, err := p.bytes(child, 256)
			stream.Codec = matroskaCodec(string(b))
			return err
		case 0x23e383:
			v, err := p.uint(child)
			defaultDuration = v
			return err
		case 0xe0, 0xe1:
			return p.children(child, func(field matroskaElement) error {
				switch field.id {
				case 0xb0, 0xba, 0x9f, 0x6264:
					v, err := p.uint(field)
					// File integrity: dimensions/audio integers must fit the wire type.
					if v > uint64(math.MaxInt) {
						return fmt.Errorf("matroska integer overflow")
					}
					switch field.id {
					case 0xb0:
						stream.Width = int(v)
					case 0xba:
						stream.Height = int(v)
					case 0x9f:
						stream.Channels = int(v)
					case 0x6264:
						stream.BitDepth = int(v)
					}
					return err
				case 0xb5, 0x78b5:
					v, err := p.float(field)
					// File integrity: sample rates must fit an integer in the wire type.
					if v >= float64(math.MaxInt) {
						return fmt.Errorf("matroska sample rate overflow")
					}
					if field.id == 0x78b5 || stream.SampleRate == 0 {
						stream.SampleRate = int(v)
					}
					return err
				case 0x2383e3:
					v, err := p.float(field)
					stream.FrameRate = v
					return err
				}
				return nil
			})
		}
		return nil
	})
	if defaultDuration > 0 && stream.Kind == protocol.FileKindVideo {
		stream.FrameRate = 1e9 / float64(defaultDuration)
	}
	if stream.Kind == protocol.FileKindAudio {
		// Matroska defines defaults when these optional audio elements are absent.
		if stream.Channels == 0 {
			stream.Channels = 1
		}
		if stream.SampleRate == 0 {
			stream.SampleRate = 8000
		}
		stream.FrameRate = 0
	}
	return stream, err
}

func matroskaCodec(id string) string {
	switch id {
	case "V_VP8":
		return "vp8"
	case "V_VP9":
		return "vp9"
	case "V_AV1":
		return "av1"
	case "V_MPEG4/ISO/AVC":
		return "h264"
	case "V_MPEGH/ISO/HEVC":
		return "hevc"
	case "A_OPUS":
		return "opus"
	case "A_VORBIS":
		return "vorbis"
	case "A_AAC":
		return "aac"
	case "A_FLAC":
		return "flac"
	case "A_MPEG/L3":
		return "mp3"
	}
	return strings.ToLower(id)
}
