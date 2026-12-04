package filedetails

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// isoBox ranges exclude the box header. Unknown boxes, including mdat, are
// skipped by offset; no allocation depends on their declared size.
type isoBox struct {
	kind       string
	start, end int64
}

type isoReader struct {
	r    io.ReaderAt
	size int64
}

func (r isoReader) bytes(b isoBox, offset, length int64) ([]byte, error) {
	// File integrity: fields must stay inside their containing box, not just the file.
	if offset < 0 || length < 0 || offset > b.end-b.start || length > b.end-b.start-offset {
		return nil, fmt.Errorf("truncated ISO %s box", b.kind)
	}
	return ReadBytes(r.r, r.size, b.start+offset, length)
}

func (r isoReader) boxes(start, end int64, visit func(isoBox) error) error {
	// File integrity: reject invalid parent ranges before following child offsets.
	if start < 0 || end < start || end > r.size {
		return fmt.Errorf("invalid ISO box range")
	}
	for start < end {
		b, err := ReadBytes(r.r, end, start, 8)
		if err != nil {
			return err
		}
		length, header := uint64(binary.BigEndian.Uint32(b)), int64(8)
		kind := string(b[4:8])
		switch length {
		case 0:
			length = uint64(end - start)
		case 1:
			b, err = ReadBytes(r.r, end, start+8, 8)
			if err != nil {
				return err
			}
			length, header = binary.BigEndian.Uint64(b), 16
		}
		// File integrity: every box advances and fits its parent, including 64-bit sizes.
		if length < uint64(header) || length > uint64(end-start) {
			return fmt.Errorf("invalid ISO %s box size %d", kind, length)
		}
		if err := visit(isoBox{kind, start + header, start + int64(length)}); err != nil {
			return err
		}
		start += int64(length)
	}
	return nil
}

func (r isoReader) children(b isoBox, skip int64, visit func(isoBox) error) error {
	// File integrity: full-box headers must fit before children are walked.
	if skip > b.end-b.start {
		return fmt.Errorf("truncated ISO %s header", b.kind)
	}
	return r.boxes(b.start+skip, b.end, visit)
}

// isoFormat inspects all compatible brands, not the filename. An unbranded
// moov-based QuickTime file is handled by the caller's magic dispatch as mov.
func (r isoReader) format(b isoBox) (string, error) {
	data, err := r.bytes(b, 0, b.end-b.start)
	if err != nil {
		return "", err
	}
	// File integrity: ftyp contains a major brand, minor version, then whole brands.
	if len(data) < 8 || len(data)%4 != 0 {
		return "", fmt.Errorf("invalid ISO ftyp brands")
	}
	format := "mp4"
	for i := 0; i < len(data); i += 4 {
		if i == 4 { // The minor version is not a brand.
			continue
		}
		switch string(data[i : i+4]) {
		case "avif", "avis":
			return "avif", nil
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1":
			format = "heic"
		case "qt  ":
			format = "mov"
		case "M4A ", "M4B ", "M4P ":
			format = "m4a"
		}
	}
	return format, nil
}

// parseISO reads structural metadata only; the cap applies to whole-image
// previews, never to media header reads. name is deliberately not used to detect
// the container or choose its MIME type.
func parseISO(source io.ReaderAt, size int64, _ string, capBytes int64) (protocol.FileDetails, error) {
	r := isoReader{source, size}
	d := protocol.FileDetails{Status: protocol.FileDetailsReady, Format: "mov"}
	var moov, meta isoBox
	if err := r.boxes(0, size, func(b isoBox) error {
		var err error
		switch b.kind {
		case "ftyp":
			d.Format, err = r.format(b)
		case "moov":
			moov = b
		case "meta":
			meta = b
		}
		return err
	}); err != nil {
		return protocol.FileDetails{}, err
	}
	if d.Format == "avif" || d.Format == "heic" {
		d.Kind, d.MIMEType = protocol.FileKindImage, "image/"+d.Format
		// Preview policy: these images need a whole-file download to display.
		if size > capBytes {
			d.Status, d.CapBytes = protocol.FileDetailsOverCap, capBytes
			return d, nil
		}
		image, err := r.image(meta)
		d.Image = image
		return d, err
	}
	media := &protocol.FileMediaDetails{Streams: []protocol.FileMediaStream{}}
	var trackDuration float64
	if err := r.children(moov, 0, func(b isoBox) error {
		switch b.kind {
		case "mvhd":
			var err error
			media.Duration, err = r.duration(b)
			return err
		case "trak":
			stream, err := r.track(b)
			if err != nil {
				return err
			}
			if stream.Kind != "" {
				media.Streams = append(media.Streams, stream)
				trackDuration = max(trackDuration, stream.Duration)
			}
		}
		return nil
	}); err != nil {
		return protocol.FileDetails{}, err
	}
	// File integrity: a supported media container must contain at least one AV track.
	if moov.kind == "" || len(media.Streams) == 0 {
		return protocol.FileDetails{}, fmt.Errorf("ISO media has no audio or video tracks")
	}
	if media.Duration == 0 { // A missing/unknown movie duration can still have timed tracks.
		media.Duration = trackDuration
	}
	d.Kind, d.MIMEType = protocol.FileKindAudio, "audio/mp4"
	for _, stream := range media.Streams {
		if stream.Kind == protocol.FileKindVideo {
			d.Kind, d.MIMEType = protocol.FileKindVideo, "video/mp4"
		}
	}
	if d.Format == "mov" {
		d.MIMEType = "video/quicktime"
	}
	if media.Duration > 0 {
		media.BitRate = isoBitRate(uint64(size), media.Duration)
	}
	d.Media = media
	return d, nil
}

func isoBitRate(size uint64, duration float64) int64 {
	value := float64(size) * 8 / duration
	// File integrity: untrusted durations and byte totals cannot overflow the wire field.
	if duration <= 0 || value >= math.MaxInt64 {
		return 0
	}
	return int64(value)
}

func (r isoReader) duration(b isoBox) (float64, error) {
	p, err := r.bytes(b, 0, 4)
	if err != nil {
		return 0, err
	}
	var timescale uint32
	var duration uint64
	switch p[0] {
	case 0:
		p, err = r.bytes(b, 12, 8)
		if err == nil {
			timescale, duration = binary.BigEndian.Uint32(p), uint64(binary.BigEndian.Uint32(p[4:]))
			if duration == math.MaxUint32 { // ISO uses all ones for unknown duration.
				return 0, nil
			}
		}
	case 1:
		p, err = r.bytes(b, 20, 12)
		if err == nil {
			timescale, duration = binary.BigEndian.Uint32(p), binary.BigEndian.Uint64(p[4:])
			if duration == math.MaxUint64 { // ISO uses all ones for unknown duration.
				return 0, nil
			}
		}
	default:
		return 0, fmt.Errorf("unsupported ISO %s version %d", b.kind, p[0])
	}
	if err != nil {
		return 0, err
	}
	// File integrity: zero timescale cannot represent seconds.
	if timescale == 0 {
		return 0, fmt.Errorf("ISO %s timescale is zero", b.kind)
	}
	return float64(duration) / float64(timescale), nil
}

func (r isoReader) track(b isoBox) (protocol.FileMediaStream, error) {
	var s protocol.FileMediaStream
	var mdia isoBox
	if err := r.children(b, 0, func(child isoBox) error {
		if child.kind == "mdia" {
			mdia = child
		}
		return nil
	}); err != nil {
		return s, err
	}
	var minf isoBox
	if err := r.children(mdia, 0, func(child isoBox) error {
		switch child.kind {
		case "mdhd":
			var err error
			s.Duration, err = r.duration(child)
			return err
		case "hdlr":
			p, err := r.bytes(child, 8, 4)
			if err != nil {
				return err
			}
			switch string(p) {
			case "vide":
				s.Kind = protocol.FileKindVideo
			case "soun":
				s.Kind = protocol.FileKindAudio
			}
		case "minf":
			minf = child
		}
		return nil
	}); err != nil {
		return s, err
	}
	if s.Kind == "" { // Non-AV tracks (timecode, subtitles, metadata) have no wire stream kind.
		return s, nil
	}
	var sampleBytes, frames uint64
	err := r.children(minf, 0, func(child isoBox) error {
		if child.kind != "stbl" {
			return nil
		}
		return r.children(child, 0, func(table isoBox) error {
			switch table.kind {
			case "stsd":
				return r.sampleDescriptions(table, &s)
			case "stsz":
				var err error
				sampleBytes, err = r.sampleSizes(table)
				return err
			case "stts":
				p, err := r.bytes(table, 0, 8)
				if err != nil {
					return err
				}
				count := int64(binary.BigEndian.Uint32(p[4:]))
				// File integrity: table counts must fit the declared box before iteration.
				if count > (table.end-table.start-8)/8 {
					return fmt.Errorf("truncated ISO stts table")
				}
				for i := range count {
					p, err = r.bytes(table, 8+i*8, 8)
					if err != nil {
						return err
					}
					frames += uint64(binary.BigEndian.Uint32(p))
				}
			}
			return nil
		})
	})
	if s.Duration > 0 {
		if sampleBytes > 0 {
			s.BitRate = isoBitRate(sampleBytes, s.Duration)
		}
		if s.Kind == protocol.FileKindVideo {
			s.FrameRate = float64(frames) / s.Duration
		}
	}
	return s, err
}

func (r isoReader) sampleSizes(b isoBox) (uint64, error) {
	p, err := r.bytes(b, 0, 12)
	if err != nil {
		return 0, err
	}
	stride, count := binary.BigEndian.Uint32(p[4:]), int64(binary.BigEndian.Uint32(p[8:]))
	if stride != 0 {
		return uint64(stride) * uint64(count), nil
	}
	// File integrity: do not follow a sample count outside its table.
	if count > (b.end-b.start-12)/4 {
		return 0, fmt.Errorf("truncated ISO stsz table")
	}
	var total uint64
	const sizesPerRead = MaxReadSize / 4
	for i := int64(0); i < count; {
		n := min(count-i, sizesPerRead)
		p, err := r.bytes(b, 12+i*4, n*4)
		if err != nil {
			return 0, err
		}
		for j := int64(0); j < n; j++ {
			total += uint64(binary.BigEndian.Uint32(p[j*4:]))
		}
		i += n
	}
	return total, nil
}

func (r isoReader) sampleDescriptions(b isoBox, s *protocol.FileMediaStream) error {
	p, err := r.bytes(b, 0, 8)
	if err != nil {
		return err
	}
	count := binary.BigEndian.Uint32(p[4:])
	var seen uint32
	err = r.children(b, 8, func(entry isoBox) error {
		seen++
		// The wire schema has one codec per track; use its first sample description.
		if seen != 1 {
			return nil
		}
		s.Codec = isoCodec(entry.kind)
		var skip int64
		if s.Kind == protocol.FileKindVideo {
			p, err := r.bytes(entry, 0, 78)
			if err != nil {
				return err
			}
			s.Width, s.Height = int(binary.BigEndian.Uint16(p[24:])), int(binary.BigEndian.Uint16(p[26:]))
			skip = 78
		} else {
			p, err := r.bytes(entry, 0, 28)
			if err != nil {
				return err
			}
			s.Channels, s.BitDepth = int(binary.BigEndian.Uint16(p[16:])), int(binary.BigEndian.Uint16(p[18:]))
			s.SampleRate = int(binary.BigEndian.Uint32(p[24:]) >> 16)
			skip = 28
			switch version := binary.BigEndian.Uint16(p[8:]); version {
			case 0:
			case 1:
				skip = 44
			case 2:
				p, err = r.bytes(entry, 28, 36)
				if err != nil {
					return err
				}
				rate := math.Float64frombits(binary.BigEndian.Uint64(p[4:]))
				// File integrity: QuickTime v2 stores a float, not a fixed-point rate.
				if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 || rate > math.MaxInt32 {
					return fmt.Errorf("invalid ISO audio sample rate")
				}
				s.SampleRate, s.Channels = int(rate), int(binary.BigEndian.Uint32(p[12:]))
				s.BitDepth, skip = int(binary.BigEndian.Uint32(p[20:])), 64
			default:
				return fmt.Errorf("unsupported ISO audio sample entry version %d", version)
			}
		}
		return r.children(entry, skip, func(config isoBox) error {
			switch config.kind {
			case "esds":
				return r.elementaryStream(config, s)
			case "btrt":
				p, err := r.bytes(config, 0, 12)
				if err != nil {
					return err
				}
				s.BitRate = int64(binary.BigEndian.Uint32(p[8:]))
			}
			return nil
		})
	})
	// File integrity: the declared count must agree with the parsed entries.
	if err == nil && (count == 0 || seen != count) {
		return fmt.Errorf("invalid ISO stsd entry count")
	}
	return err
}

func isoCodec(kind string) string {
	switch kind {
	case "avc1", "avc3":
		return "h264"
	case "hvc1", "hev1":
		return "hevc"
	case "av01":
		return "av1"
	case "vp09":
		return "vp9"
	case "mp4a":
		return "aac"
	case "mp4v":
		return "mpeg4"
	case "ac-3":
		return "ac3"
	case "ec-3":
		return "eac3"
	case "Opus":
		return "opus"
	case "fLaC":
		return "flac"
	default:
		return kind
	}
}
