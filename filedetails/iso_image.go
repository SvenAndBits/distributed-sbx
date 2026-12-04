package filedetails

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func (r isoReader) image(meta isoBox) (*protocol.FileImageDetails, error) {
	// File integrity: image properties and item locations belong to a meta box.
	if meta.kind == "" {
		return nil, fmt.Errorf("ISO image has no meta box")
	}
	var primary uint32
	var properties, associations, locations, info, idat isoBox
	err := r.children(meta, 4, func(b isoBox) error {
		switch b.kind {
		case "pitm":
			p, err := r.bytes(b, 0, b.end-b.start)
			if err != nil {
				return err
			}
			c := isoCursor{data: p}
			version := c.uint(1)
			c.uint(3)
			width := 2
			if version == 1 {
				width = 4
			}
			// Version handling: only the two defined primary-item layouts are understood.
			if version > 1 {
				return fmt.Errorf("unsupported ISO pitm version %d", version)
			}
			primary = uint32(c.uint(width))
			return c.err
		case "iprp":
			return r.children(b, 0, func(child isoBox) error {
				switch child.kind {
				case "ipco":
					properties = child
				case "ipma":
					associations = child
				}
				return nil
			})
		case "iloc":
			locations = b
		case "iinf":
			info = b
		case "idat":
			idat = b
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	selected, err := r.imageAssociations(associations, primary)
	if err != nil {
		return nil, err
	}
	image := &protocol.FileImageDetails{}
	var index uint64
	err = r.children(properties, 0, func(b isoBox) error {
		index++
		if index > 0x7fff || !selected[uint16(index)] { // ipma property indexes have at most 15 bits; only selected primary properties apply.
			return nil
		}
		switch b.kind {
		case "ispe":
			p, err := r.bytes(b, 0, 12)
			if err != nil {
				return err
			}
			image.Width, image.Height = int(binary.BigEndian.Uint32(p[4:])), int(binary.BigEndian.Uint32(p[8:]))
		case "pixi":
			p, err := r.bytes(b, 0, 5)
			if err != nil {
				return err
			}
			depths, err := r.bytes(b, 5, int64(p[4]))
			if err != nil {
				return err
			}
			for _, depth := range depths {
				image.BitDepth = max(image.BitDepth, int(depth))
			}
		case "av1C":
			p, err := r.bytes(b, 0, 3)
			if err != nil {
				return err
			}
			image.BitDepth = 8
			if p[2]&0x40 != 0 {
				image.BitDepth = 10
				if p[2]&0x20 != 0 {
					image.BitDepth = 12
				}
			}
		case "hvcC":
			p, err := r.bytes(b, 0, 19)
			if err != nil {
				return err
			}
			image.BitDepth = 8 + int(p[17]&7)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// File integrity: dimensions must come from the selected primary item's properties.
	if image.Width == 0 || image.Height == 0 {
		return nil, fmt.Errorf("ISO image has no primary dimensions")
	}
	exifID, err := r.exifItem(info)
	if err != nil {
		return nil, err
	}
	if exifID != 0 {
		payload, err := r.imageItem(locations, idat, exifID)
		if err != nil {
			return nil, err
		}
		// File integrity: HEIF's EXIF item starts with an offset to its TIFF header.
		if len(payload) < 4 || uint64(binary.BigEndian.Uint32(payload))+4 > uint64(len(payload)) {
			return nil, fmt.Errorf("invalid HEIF EXIF offset")
		}
		tiff := payload[4+int(binary.BigEndian.Uint32(payload)):]
		image.EXIF, err = ParseEXIF(bytes.NewReader(tiff), int64(len(tiff)))
		if err != nil {
			return nil, fmt.Errorf("parse HEIF EXIF: %w", err)
		}
	}
	return image, nil
}

func (r isoReader) imageAssociations(b isoBox, primary uint32) (map[uint16]bool, error) {
	p, err := r.bytes(b, 0, b.end-b.start)
	if err != nil {
		return nil, err
	}
	c := isoCursor{data: p}
	version, flags, count := c.uint(1), c.uint(3), c.uint(4)
	// Version handling: item IDs widen at version 1; no other layout is defined.
	if version > 1 {
		return nil, fmt.Errorf("unsupported ISO ipma version %d", version)
	}
	selected := make(map[uint16]bool)
	for i := uint64(0); i < count && c.err == nil; i++ {
		width := 2
		if version == 1 {
			width = 4
		}
		id, n := c.uint(width), c.uint(1)
		for j := uint64(0); j < n && c.err == nil; j++ {
			width, mask := 1, uint64(0x7f)
			if flags&1 != 0 {
				width, mask = 2, 0x7fff
			}
			property := c.uint(width) & mask
			if id == uint64(primary) {
				selected[uint16(property)] = true
			}
		}
	}
	return selected, c.err
}

func (r isoReader) exifItem(b isoBox) (uint32, error) {
	if b.kind == "" { // EXIF is optional; absence of iinf means no named metadata items.
		return 0, nil
	}
	p, err := r.bytes(b, 0, 4)
	if err != nil {
		return 0, err
	}
	skip := int64(6)
	if p[0] != 0 {
		skip = 8
	}
	var id uint32
	err = r.children(b, skip, func(entry isoBox) error {
		if entry.kind != "infe" {
			return nil
		}
		p, err := r.bytes(entry, 0, 4)
		if err != nil {
			return err
		}
		var width int64
		switch p[0] {
		case 0, 1: // These layouts predate typed items and cannot identify EXIF by item_type.
			return nil
		case 2:
			width = 2
		case 3:
			width = 4
		default:
			return fmt.Errorf("unsupported ISO infe version %d", p[0])
		}
		p, err = r.bytes(entry, 4, width+6)
		if err != nil {
			return err
		}
		if string(p[width+2:]) == "Exif" {
			c := isoCursor{data: p}
			id = uint32(c.uint(int(width)))
		}
		return nil
	})
	return id, err
}

func (r isoReader) imageItem(b, idat isoBox, item uint32) ([]byte, error) {
	p, err := r.bytes(b, 0, b.end-b.start)
	if err != nil {
		return nil, err
	}
	c := isoCursor{data: p}
	version := c.uint(1)
	c.uint(3)
	// Version handling: iloc versions 0–2 specify file/idat extents and item-ID widths.
	if version > 2 {
		return nil, fmt.Errorf("unsupported ISO iloc version %d", version)
	}
	sizes, baseSizes := c.uint(1), c.uint(1)
	offsetWidth, lengthWidth, baseWidth := int(sizes>>4), int(sizes&15), int(baseSizes>>4)
	indexWidth := 0
	if version != 0 {
		indexWidth = int(baseSizes & 15)
	}
	idWidth := 2
	if version == 2 {
		idWidth = 4
	}
	count := c.uint(idWidth)
	var payload []byte
	found := false
	for i := uint64(0); i < count && c.err == nil; i++ {
		id := c.uint(idWidth)
		method := uint64(0)
		if version != 0 {
			method = c.uint(2) & 15
		}
		reference, base, extents := c.uint(2), c.uint(baseWidth), c.uint(2)
		for j := uint64(0); j < extents && c.err == nil; j++ {
			c.uint(indexWidth)
			offset, length := c.uint(offsetWidth), c.uint(lengthWidth)
			if id != uint64(item) || c.err != nil {
				continue
			}
			found = true
			// File integrity: EXIF must reside in this file or this meta's idat, not an external item.
			if reference != 0 || method > 1 || (method == 1 && idat.kind == "") {
				return nil, fmt.Errorf("unsupported HEIF EXIF item location")
			}
			container := isoBox{"EXIF", 0, r.size}
			if method == 1 {
				container = idat
			}
			limit := uint64(container.end - container.start)
			// File integrity and allocation bound: validate additions before converting to int64.
			if base > limit || offset > limit-base || length > limit-base-offset || length > uint64(MaxReadSize)-uint64(len(payload)) {
				return nil, fmt.Errorf("invalid HEIF EXIF extent")
			}
			data, err := r.bytes(container, int64(base+offset), int64(length))
			if err != nil {
				return nil, err
			}
			payload = append(payload, data...)
		}
	}
	if c.err != nil {
		return nil, c.err
	}
	// File integrity: a declared EXIF item must have a readable location.
	if !found {
		return nil, fmt.Errorf("HEIF EXIF item has no extents")
	}
	return payload, nil
}

// isoCursor handles variable-width integers in small HEIF index boxes. Large
// image/media payloads are never read into it.
type isoCursor struct {
	data []byte
	err  error
}

func (c *isoCursor) uint(width int) uint64 {
	if c.err != nil {
		return 0
	}
	// File integrity: integer widths and remaining bytes must fit before slicing.
	if width < 0 || width > 8 || width > len(c.data) {
		c.err = fmt.Errorf("invalid or truncated ISO item index")
		return 0
	}
	var value uint64
	for _, b := range c.data[:width] {
		value = value<<8 | uint64(b)
	}
	c.data = c.data[width:]
	return value
}
