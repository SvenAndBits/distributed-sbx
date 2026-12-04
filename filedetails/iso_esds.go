package filedetails

import (
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// elementaryStream follows the fixed ES -> decoder config -> decoder specific
// descriptor path. Descriptor lengths are validated before slicing; nesting
// from untrusted input never causes recursive traversal.
func (r isoReader) elementaryStream(b isoBox, stream *protocol.FileMediaStream) error {
	p, err := r.bytes(b, 4, b.end-b.start-4)
	if err != nil {
		return err
	}
	c := isoCursor{data: p}
	es := isoCursor{data: c.descriptor(3)}
	es.uint(2) // ES_ID
	flags := es.uint(1)
	if flags&0x80 != 0 { // ES descriptor includes a dependency ID.
		es.uint(2)
	}
	if flags&0x40 != 0 { // ES descriptor includes a URL whose length precedes its bytes.
		length := es.uint(1)
		for range length {
			es.uint(1)
		}
	}
	if flags&0x20 != 0 { // ES descriptor includes an OCR stream ID.
		es.uint(2)
	}
	decoder := isoCursor{data: es.descriptor(4)}
	object := decoder.uint(1)
	decoder.uint(1) // streamType, upstream and reserved
	decoder.uint(3) // decoder buffer size
	decoder.uint(4) // maximum bitrate
	stream.BitRate = int64(decoder.uint(4))
	for _, cursor := range []*isoCursor{&c, &es, &decoder} {
		if cursor.err != nil {
			return cursor.err
		}
	}
	switch object {
	case 0x69, 0x6b:
		stream.Codec = "mp3"
	case 0x40, 0x66, 0x67, 0x68:
		stream.Codec = "aac"
		// DecoderSpecificInfo may be omitted; the sample entry still has audio parameters.
		if len(decoder.data) == 0 {
			return nil
		}
		asc := decoder.descriptor(5)
		if decoder.err != nil {
			return decoder.err
		}
		bits := isoBits{data: asc}
		objectType := bits.uint(5)
		if objectType == 31 { // Extended MPEG-4 audio object types add six more bits.
			objectType = 32 + bits.uint(6)
		}
		rate := bits.audioRate()
		channels := bits.uint(4)
		if objectType == 5 || objectType == 29 { // Explicit SBR/PS advertises the output rate separately.
			rate = bits.audioRate()
		}
		if bits.err != nil {
			return bits.err
		}
		stream.SampleRate = int(rate)
		// Channel configuration 0 uses a program config element, not a channel count.
		if channels > 0 && channels <= 7 {
			stream.Channels = int(channels)
			if channels == 7 {
				stream.Channels = 8
			}
		}
	}
	return nil
}

func (c *isoCursor) descriptor(want uint64) []byte {
	tag := c.uint(1)
	var length uint64
	for i := range 4 {
		value := c.uint(1)
		length = length<<7 | value&0x7f
		if value&0x80 == 0 {
			break
		}
		if i == 3 { // File integrity: descriptor length encodings use at most four bytes.
			c.err = fmt.Errorf("invalid ISO descriptor length")
		}
	}
	if c.err != nil {
		return nil
	}
	// File integrity: required descriptors must have the expected tag and fit their parent.
	if tag != want || length > uint64(len(c.data)) {
		c.err = fmt.Errorf("invalid ISO descriptor %d, expected %d", tag, want)
		return nil
	}
	data := c.data[:int(length)]
	c.data = c.data[int(length):]
	return data
}

type isoBits struct {
	data []byte
	pos  int
	err  error
}

func (b *isoBits) uint(width int) uint32 {
	if b.err != nil {
		return 0
	}
	// File integrity: an AudioSpecificConfig field must fit in its descriptor.
	if width > len(b.data)*8-b.pos {
		b.err = fmt.Errorf("truncated ISO audio configuration")
		return 0
	}
	var value uint32
	for range width {
		value = value<<1 | uint32((b.data[b.pos/8]>>(7-b.pos%8))&1)
		b.pos++
	}
	return value
}

func (b *isoBits) audioRate() uint32 {
	index := b.uint(4)
	if index == 15 { // Explicit sample frequency uses a 24-bit value.
		return b.uint(24)
	}
	rates := [...]uint32{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
	// File integrity: 13 and 14 are reserved frequency indexes.
	if index >= uint32(len(rates)) {
		b.err = fmt.Errorf("invalid ISO audio sample frequency index %d", index)
		return 0
	}
	return rates[index]
}
