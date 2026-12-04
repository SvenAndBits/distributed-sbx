package filedetails

import (
	"encoding/binary"
	"fmt"
	"io"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type (
	tiffReader struct {
		r     io.ReaderAt
		size  int64
		order binary.ByteOrder
		first int64
	}
	tiffEntry struct {
		tag, typ uint16
		count    uint32
		raw      []byte
	}
)

func openTIFF(r io.ReaderAt, size int64) (tiffReader, error) {
	b, err := ReadBytes(r, size, 0, 8)
	if err != nil {
		return tiffReader{}, err
	}
	var order binary.ByteOrder
	switch string(b[:4]) {
	case "II\x2a\x00":
		order = binary.LittleEndian
	case "MM\x00\x2a":
		order = binary.BigEndian
	default:
		return tiffReader{}, fmt.Errorf("invalid TIFF header")
	}
	return tiffReader{r, size, order, int64(order.Uint32(b[4:]))}, nil
}

func (t tiffReader) entries(offset int64) ([]tiffEntry, error) {
	b, err := ReadBytes(t.r, t.size, offset, 2)
	if err != nil {
		return nil, err
	}
	n := int64(t.order.Uint16(b))
	b, err = ReadBytes(t.r, t.size, offset+2, n*12+4)
	if err != nil {
		return nil, err
	}
	entries := make([]tiffEntry, int(n))
	var seen [1 << 16]bool
	for i := range entries {
		p := b[i*12:]
		tag := t.order.Uint16(p)
		// Format validation: tags must be unique within every TIFF directory.
		// Reject duplicates before reading any payload, preventing repeated reads
		// and allocations of one aliased value through thousands of entries.
		if seen[tag] {
			return nil, fmt.Errorf("duplicate TIFF tag 0x%04x", tag)
		}
		seen[tag] = true
		entries[i] = tiffEntry{tag, t.order.Uint16(p[2:]), t.order.Uint32(p[4:]), p[8:12]}
	}
	return entries, nil
}

func (t tiffReader) value(e tiffEntry) ([]byte, error) {
	var width int64
	switch e.typ {
	case 1, 2, 7:
		width = 1
	case 3:
		width = 2
	case 4, 9:
		width = 4
	case 5, 10:
		width = 8
	default:
		return nil, fmt.Errorf("unsupported TIFF field type %d", e.typ)
	}
	n := int64(e.count) * width
	if n <= 4 {
		return e.raw[:n], nil
	}
	return ReadBytes(t.r, t.size, int64(t.order.Uint32(e.raw)), n)
}

func (t tiffReader) number(e tiffEntry) (float64, error) {
	b, err := t.value(e)
	if err != nil {
		return 0, err
	}
	// Input validation: numeric fields require at least one complete value.
	if e.count == 0 {
		return 0, fmt.Errorf("empty TIFF numeric field")
	}
	switch e.typ {
	case 1:
		return float64(b[0]), nil
	case 3:
		return float64(t.order.Uint16(b)), nil
	case 4:
		return float64(t.order.Uint32(b)), nil
	case 9:
		return float64(int32(t.order.Uint32(b))), nil
	case 5, 10:
		a, z := float64(t.order.Uint32(b)), float64(t.order.Uint32(b[4:]))
		if e.typ == 10 {
			a, z = float64(int32(t.order.Uint32(b))), float64(int32(t.order.Uint32(b[4:])))
		}
		// Input validation: malformed rationals must not produce infinity in JSON.
		if z == 0 {
			return 0, fmt.Errorf("TIFF rational denominator is zero")
		}
		return a / z, nil
	}
	return 0, fmt.Errorf("TIFF field is not numeric")
}

// ParseEXIF reads a TIFF-encoded EXIF payload, without a JPEG Exif prefix or HEIC
// offset prefix. It follows only the primary, EXIF and GPS directories, never
// arbitrary linked lists supplied by a file. It also serves JPEG, TIFF and HEIC.
func ParseEXIF(r io.ReaderAt, size int64) (*protocol.FileEXIF, error) {
	t, err := openTIFF(r, size)
	if err != nil {
		return nil, err
	}
	entries, err := t.entries(t.first)
	if err != nil {
		return nil, err
	}
	d := &protocol.FileEXIF{}
	var exifOffset, gpsOffset int64
	for _, e := range entries {
		switch e.tag {
		case 0x8769, 0x8825:
			n, err := t.number(e)
			if err != nil {
				return nil, err
			}
			if e.tag == 0x8769 {
				exifOffset = int64(n)
			} else {
				gpsOffset = int64(n)
			}
		default:
			if err := t.exifField(d, e); err != nil {
				return nil, err
			}
		}
	}
	if exifOffset != 0 {
		entries, err = t.entries(exifOffset)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if err := t.exifField(d, e); err != nil {
				return nil, err
			}
		}
	}
	if gpsOffset != 0 {
		if err := t.gpsFields(d, gpsOffset); err != nil {
			return nil, err
		}
	}
	if *d == (protocol.FileEXIF{}) {
		return nil, nil
	}
	return d, nil
}

func (t tiffReader) exifField(d *protocol.FileEXIF, e tiffEntry) error {
	switch e.tag {
	case 0x010f, 0x0110, 0x0131, 0x0132, 0x9003, 0xa434:
		b, err := t.value(e)
		if err != nil {
			return err
		}
		s := strings.TrimRight(string(b), "\x00")
		switch e.tag {
		case 0x010f:
			d.Make = s
		case 0x0110:
			d.Model = s
		case 0x0131:
			d.Software = s
		case 0x0132, 0x9003:
			d.DateTime = s
		case 0xa434:
			d.LensModel = s
		}
	case 0x0112, 0x829a, 0x829d, 0x8827, 0x920a:
		n, err := t.number(e)
		if err != nil {
			return err
		}
		switch e.tag {
		case 0x0112:
			d.Orientation = int(n)
		case 0x829a:
			d.ExposureTime = n
		case 0x829d:
			d.FNumber = n
		case 0x8827:
			d.ISO = int(n)
		case 0x920a:
			d.FocalLength = n
		}
	}
	return nil
}

func (t tiffReader) gpsFields(d *protocol.FileEXIF, offset int64) error {
	entries, err := t.entries(offset)
	if err != nil {
		return err
	}
	var lat, lon *float64
	var latRef, lonRef string
	for _, e := range entries {
		switch e.tag {
		case 1, 3:
			b, err := t.value(e)
			if err != nil {
				return err
			}
			if e.tag == 1 {
				latRef = strings.TrimRight(string(b), "\x00")
			} else {
				lonRef = strings.TrimRight(string(b), "\x00")
			}
		case 2, 4:
			// Input validation: GPS coordinates consist of exactly three rationals.
			if e.typ != 5 || e.count != 3 {
				return fmt.Errorf("invalid EXIF GPS coordinate")
			}
			b, err := t.value(e)
			if err != nil {
				return err
			}
			degrees := 0.0
			for i, scale := range []float64{1, 60, 3600} {
				a, z := t.order.Uint32(b[i*8:]), t.order.Uint32(b[i*8+4:])
				if z == 0 {
					return fmt.Errorf("EXIF GPS denominator is zero")
				}
				degrees += float64(a) / float64(z) / scale
			}
			if e.tag == 2 {
				lat = &degrees
			} else {
				lon = &degrees
			}
		}
	}
	if lat != nil && (latRef == "N" || latRef == "S") {
		if latRef == "S" {
			*lat = -*lat
		}
		d.Latitude = lat
	}
	if lon != nil && (lonRef == "E" || lonRef == "W") {
		if lonRef == "W" {
			*lon = -*lon
		}
		d.Longitude = lon
	}
	return nil
}

func parseTIFF(r io.ReaderAt, size int64) (*protocol.FileImageDetails, error) {
	t, err := openTIFF(r, size)
	if err != nil {
		return nil, err
	}
	entries, err := t.entries(t.first)
	if err != nil {
		return nil, err
	}
	d := &protocol.FileImageDetails{BitDepth: 1}
	for _, e := range entries {
		switch e.tag {
		case 256, 257, 258, 262:
			n, err := t.number(e)
			if err != nil {
				return nil, err
			}
			switch e.tag {
			case 256:
				d.Width = int(n)
			case 257:
				d.Height = int(n)
			case 258:
				d.BitDepth = int(n)
			case 262:
				switch int(n) {
				case 0, 1:
					d.ColorModel = "Gray"
				case 2:
					d.ColorModel = "RGB"
				case 3:
					d.ColorModel = "Indexed"
				case 5:
					d.ColorModel = "CMYK"
				case 6:
					d.ColorModel = "YCbCr"
				case 8:
					d.ColorModel = "CIELab"
				}
			}
		}
	}
	// Input validation: a TIFF without dimensions cannot describe an image.
	if d.Width <= 0 || d.Height <= 0 {
		return nil, fmt.Errorf("TIFF has no positive image dimensions")
	}
	d.EXIF, err = ParseEXIF(r, size)
	return d, err
}
