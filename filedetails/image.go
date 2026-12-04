package filedetails

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"golang.org/x/image/bmp"
	"golang.org/x/image/webp"
)

func parseImage(r io.ReaderAt, size int64, format string) (*protocol.FileImageDetails, error) {
	if format == "svg" {
		return parseSVG(r, size)
	}
	if format == "tiff" {
		return parseTIFF(r, size)
	}
	s, err := Section(r, size, 0, size)
	if err != nil {
		return nil, err
	}
	var c image.Config
	switch format {
	case "png":
		c, err = png.DecodeConfig(s)
	case "jpeg":
		c, err = jpeg.DecodeConfig(s)
	case "gif":
		c, err = gif.DecodeConfig(s)
	case "webp":
		c, err = webp.DecodeConfig(s)
	case "bmp":
		c, err = bmp.DecodeConfig(s)
	}
	if err != nil {
		return nil, fmt.Errorf("decode image header: %w", err)
	}
	d := &protocol.FileImageDetails{Width: c.Width, Height: c.Height, ColorModel: colorName(c.ColorModel)}
	switch format {
	case "png":
		b, err := ReadBytes(r, size, 0, 26)
		if err != nil {
			return nil, err
		}
		d.BitDepth = int(b[24])
		switch b[25] {
		case 0:
			d.ColorModel = "Gray"
		case 2:
			d.ColorModel = "RGB"
		case 3:
			d.ColorModel = "Indexed"
		case 4:
			d.ColorModel = "GrayAlpha"
		case 6:
			d.ColorModel = "RGBA"
		}
	case "gif":
		depth, err := gifBitDepth(r, size)
		if err != nil {
			return nil, err
		}
		d.BitDepth = depth
		d.ColorModel = "Indexed"
	case "webp":
		d.BitDepth = 8
	case "bmp":
		b, err := ReadBytes(r, size, 0, min(size, 30))
		if err != nil {
			return nil, err
		}
		// Input validation: the core header stores bpp at a different offset.
		if len(b) < 26 {
			return nil, io.ErrUnexpectedEOF
		}
		at := 28
		if binary.LittleEndian.Uint32(b[14:]) == 12 {
			at = 24
		}
		if len(b) < at+2 {
			return nil, io.ErrUnexpectedEOF
		}
		bits := int(binary.LittleEndian.Uint16(b[at:]))
		if bits <= 8 {
			d.ColorModel = "Indexed"
			d.BitDepth = bits
		} else {
			d.BitDepth = 8
			d.ColorModel = "RGB"
			if bits == 16 {
				d.BitDepth = 5
			}
		}
	case "jpeg":
		d.BitDepth, d.EXIF, err = jpegMetadata(r, size)
		if err != nil {
			return nil, err
		}
	}
	return d, nil
}

func gifBitDepth(r io.ReaderAt, size int64) (int, error) {
	b, err := ReadBytes(r, size, 0, 13)
	if err != nil {
		return 0, err
	}
	if b[10]&0x80 != 0 {
		return int(b[10]&7) + 1, nil
	}
	// Without a global palette, the first image's local palette defines indices.
	for offset := int64(13); offset < size; {
		b, err := ReadBytes(r, size, offset, 1)
		if err != nil {
			return 0, err
		}
		switch b[0] {
		case 0x2c:
			b, err := ReadBytes(r, size, offset+1, 9)
			if err != nil {
				return 0, err
			}
			// Input validation: a GIF image requires a global or local palette.
			if b[8]&0x80 == 0 {
				return 0, fmt.Errorf("GIF image has no palette")
			}
			return int(b[8]&7) + 1, nil
		case 0x21:
			offset += 2 // extension introducer and label
			for {
				b, err := ReadBytes(r, size, offset, 1)
				if err != nil {
					return 0, err
				}
				offset += 1 + int64(b[0])
				if b[0] == 0 {
					break
				}
			}
		default:
			return 0, fmt.Errorf("GIF has no image descriptor")
		}
	}
	return 0, io.ErrUnexpectedEOF
}

func colorName(m color.Model) string {
	switch m {
	case color.GrayModel, color.Gray16Model:
		return "Gray"
	case color.YCbCrModel:
		return "YCbCr"
	case color.NYCbCrAModel:
		return "YCbCrAlpha"
	case color.CMYKModel:
		return "CMYK"
	case color.RGBAModel, color.RGBA64Model, color.NRGBAModel, color.NRGBA64Model:
		return "RGBA"
	}
	return ""
}

func jpegMetadata(r io.ReaderAt, size int64) (int, *protocol.FileEXIF, error) {
	var exif *protocol.FileEXIF
	depth := 0
	for offset := int64(2); offset < size; {
		marker, err := ReadBytes(r, size, offset, 2)
		if err != nil {
			return 0, nil, err
		}
		// Input validation: marker padding is permitted, arbitrary bytes are not.
		if marker[0] != 0xff {
			return 0, nil, fmt.Errorf("invalid JPEG marker")
		}
		if marker[1] == 0xff {
			offset++
			continue
		}
		if marker[1] == 0xda || marker[1] == 0xd9 {
			break
		}
		if marker[1] == 1 || (marker[1] >= 0xd0 && marker[1] <= 0xd7) {
			offset += 2
			continue
		}
		length, err := ReadBytes(r, size, offset+2, 2)
		if err != nil {
			return 0, nil, err
		}
		n := int64(binary.BigEndian.Uint16(length))
		// Input validation: segment lengths include the two-byte length field.
		if n < 2 {
			return 0, nil, fmt.Errorf("invalid JPEG segment length")
		}
		seg, err := Section(r, size, offset+4, n-2)
		if err != nil {
			return 0, nil, err
		}
		if marker[1] == 0xe1 && n >= 8 {
			prefix, err := ReadBytes(r, size, offset+4, 6)
			if err != nil {
				return 0, nil, err
			}
			if string(prefix) == "Exif\x00\x00" {
				exif, err = ParseEXIF(io.NewSectionReader(seg, 6, n-8), n-8)
				if err != nil {
					return 0, nil, err
				}
			}
		}
		if marker[1] >= 0xc0 && marker[1] <= 0xcf && marker[1] != 0xc4 && marker[1] != 0xc8 && marker[1] != 0xcc {
			b, err := ReadBytes(r, size, offset+4, 1)
			if err != nil {
				return 0, nil, err
			}
			depth = int(b[0])
		}
		offset += 2 + n
	}
	return depth, exif, nil
}
