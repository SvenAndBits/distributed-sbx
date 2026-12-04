package filedetails

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"time"
	"unicode/utf16"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/ulikunitz/xz/lzma"
)

// 7z stores entry metadata in a separate header, often compressed with LZMA.
// Only that header is decoded. Entry coder graphs are read, never executed.
func archive7z(r io.ReaderAt, size int64, a *protocol.FileArchiveDetails) error {
	h, err := ReadBytes(r, size, 0, 32)
	if err != nil {
		return err
	}
	if !bytes.Equal(h[:6], []byte("7z\xbc\xaf\x27\x1c")) || h[6] != 0 || crc32.ChecksumIEEE(h[12:]) != binary.LittleEndian.Uint32(h[8:]) {
		return fmt.Errorf("invalid 7z signature or start header")
	}
	offset, length := binary.LittleEndian.Uint64(h[12:]), binary.LittleEndian.Uint64(h[20:])
	// Data integrity: unsigned header ranges must stay inside the physical file.
	if offset > uint64(size-32) || length > uint64(size-32)-offset {
		return fmt.Errorf("7z header outside file")
	}
	// Format presence: a 7z archive with no next header contains no entries.
	if length == 0 {
		a.CompressedSize = new(int64)
		return nil
	}
	s := io.NewSectionReader(r, 32+int64(offset), int64(length))
	b, err := io.ReadAll(s)
	if err != nil {
		return fmt.Errorf("read 7z header: %w", err)
	}
	if uint64(len(b)) != length || crc32.ChecksumIEEE(b) != binary.LittleEndian.Uint32(h[28:]) {
		return fmt.Errorf("invalid 7z header length or checksum")
	}
	c := archive7Cursor{Reader: bytes.NewReader(b)}
	id := c.byte()
	if id == 0x17 { // EncodedHeader
		streams := archive7StreamsRead(&c)
		if c.err != nil {
			return c.err
		}
		if c.Len() != 0 || len(streams.folders) != 1 || len(streams.packed) != 1 || len(streams.folders[0].coders) != 1 {
			return fmt.Errorf("unsupported 7z encoded header graph")
		}
		f := streams.folders[0]
		if f.inputs != 1 || f.outputs != 1 || len(f.sizes) != 1 {
			return fmt.Errorf("invalid 7z encoded header streams")
		}
		b, err = archive7Decode(r, size, streams.position, streams.packed[0], f.sizes[0], f.coders[0])
		if err != nil {
			return err
		}
		if f.crc != nil && crc32.ChecksumIEEE(b) != *f.crc {
			return fmt.Errorf("invalid 7z decoded header checksum")
		}
		c = archive7Cursor{Reader: bytes.NewReader(b)}
		id = c.byte()
	}
	if id != 1 { // Header
		return fmt.Errorf("invalid 7z header type %d", id)
	}
	var streams archive7Streams
	var seen [256]bool
	var previous byte
	for id = c.byte(); id != 0 && c.err == nil; id = c.byte() {
		if !c.property(&seen, id, "header") {
			return c.err
		}
		// Format integrity: stream metadata must precede the file properties that use it.
		if id < previous {
			return fmt.Errorf("7z header property %d is out of order", id)
		}
		previous = id
		switch id {
		case 2: // ArchiveProperties
			var properties [256]bool
			for p := c.byte(); p != 0 && c.err == nil; p = c.byte() {
				if !c.property(&properties, p, "archive") {
					return c.err
				}
				c.take(c.uint())
			}
		case 4: // MainStreamsInfo
			streams = archive7StreamsRead(&c)
		case 5: // FilesInfo
			if err := archive7Files(&c, streams, a); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported 7z header property %d", id)
		}
	}
	if c.err != nil {
		return c.err
	}
	if c.Len() != 0 {
		return fmt.Errorf("trailing 7z header data")
	}
	// Data integrity: stream positions are relative to the 32-byte start header.
	if streams.position > uint64(size-32) {
		return fmt.Errorf("7z packed stream position outside file")
	}
	var packed int64
	for _, n := range streams.packed {
		// Data integrity: packed totals must fit the wire size and the physical file.
		if n > uint64(size-32)-streams.position-uint64(packed) {
			return fmt.Errorf("7z packed streams exceed file size")
		}
		packed += int64(n)
	}
	a.CompressedSize = &packed
	return nil
}

type archive7Cursor struct {
	*bytes.Reader
	err error
}

func (c *archive7Cursor) property(seen *[256]bool, id byte, scope string) bool {
	// Format integrity: metadata properties are unique. Dummy properties are
	// padding, may repeat, and carry no state that a later property can overwrite.
	if id == 25 {
		return true
	}
	if seen[id] {
		c.err = fmt.Errorf("duplicate 7z %s property %d", scope, id)
		return false
	}
	seen[id] = true
	return true
}

func (c *archive7Cursor) byte() byte {
	if c.err != nil { // Propagate malformed input without using later header fields.
		return 0
	}
	b, err := c.ReadByte()
	c.err = err
	return b
}

func (c *archive7Cursor) uint() uint64 {
	b := c.byte()
	var n uint64
	mask := byte(0x80)
	for i := range 8 {
		if b&mask == 0 {
			return n | uint64(b&(mask-1))<<(8*i)
		}
		n |= uint64(c.byte()) << (8 * i)
		mask >>= 1
	}
	return n
}

func (c *archive7Cursor) take(n uint64) []byte {
	// Data integrity: validate before allocation, including truncated property bodies.
	if c.err != nil || n > uint64(c.Len()) {
		c.err = io.ErrUnexpectedEOF
		return nil
	}
	b := make([]byte, int(n))
	_, c.err = io.ReadFull(c.Reader, b)
	return b
}

func (c *archive7Cursor) count(n uint64) int {
	// Data integrity: each counted item requires at least one encoded byte.
	if n > uint64(c.Len()) {
		c.err = fmt.Errorf("7z item count exceeds header length")
		return 0
	}
	return int(n)
}

func (c *archive7Cursor) expect(want byte) {
	if got := c.byte(); c.err == nil && got != want {
		c.err = fmt.Errorf("invalid 7z property %d, expected %d", got, want)
	}
}

func (c *archive7Cursor) bools(n int, optional bool) []bool {
	all := optional && c.byte() != 0
	// Data integrity: bitsets must fit the header, even when the count was encoded separately.
	if !all && (n+7)/8 > c.Len() {
		c.err = io.ErrUnexpectedEOF
		return nil
	}
	values := make([]bool, n)
	var b byte
	for i := range values {
		if !all && i%8 == 0 {
			b = c.byte()
		}
		values[i] = all || b&(0x80>>uint(i%8)) != 0
	}
	return values
}

func (c *archive7Cursor) digests(n int) []*uint32 {
	all := c.byte() != 0
	// Data integrity: implicit all-defined CRC arrays still need four bytes per
	// item. Validate before allocating from a sum of untrusted substream counts.
	if all && n > c.Len()/4 {
		c.err = io.ErrUnexpectedEOF
		return nil
	}
	var defined []bool
	if all {
		defined = make([]bool, n)
		for i := range defined {
			defined[i] = true
		}
	} else {
		defined = c.bools(n, false)
	}
	values := make([]*uint32, len(defined))
	for i, ok := range defined {
		if ok {
			b := c.take(4)
			if c.err == nil {
				v := binary.LittleEndian.Uint32(b)
				values[i] = &v
			}
		}
	}
	return values
}

type (
	archive7Coder  struct{ id, props []byte }
	archive7Folder struct {
		coders          []archive7Coder
		inputs, outputs int
		packed          int
		sizes           []uint64
		subSizes        []uint64
		subCount        int
		crc             *uint32
	}
)

type archive7Streams struct {
	position uint64
	packed   []uint64
	folders  []archive7Folder
}

func archive7FolderRead(c *archive7Cursor) archive7Folder {
	f := archive7Folder{subCount: 1}
	n := c.count(c.uint())
	for range n {
		flags := c.byte()
		coder := archive7Coder{id: c.take(uint64(flags & 15))}
		in, out := 1, 1
		if flags&0x10 != 0 {
			in, out = c.count(c.uint()), c.count(c.uint())
		}
		// Data integrity: complex/alternative coder graphs must not create invalid stream indices.
		if flags&0xc0 != 0 || len(coder.id) == 0 || in == 0 || out == 0 || f.inputs > c.Len()-in || f.outputs > c.Len()-out {
			c.err = fmt.Errorf("invalid 7z coder streams")
			return f
		}
		f.inputs += in
		f.outputs += out
		if flags&0x20 != 0 {
			coder.props = c.take(c.uint())
		}
		f.coders = append(f.coders, coder)
	}
	if f.outputs == 0 || f.outputs > f.inputs { // Data integrity: bind pairs leave at least one packed input.
		c.err = fmt.Errorf("invalid 7z folder stream count")
		return f
	}
	usedIn, usedOut := make(map[uint64]bool), make(map[uint64]bool)
	for range f.outputs - 1 {
		in, out := c.uint(), c.uint()
		if in >= uint64(f.inputs) || out >= uint64(f.outputs) || usedIn[in] || usedOut[out] {
			c.err = fmt.Errorf("invalid 7z bind pair")
			return f
		}
		usedIn[in], usedOut[out] = true, true
	}
	f.packed = f.inputs - f.outputs + 1
	if f.packed != 1 {
		for range f.packed {
			in := c.uint()
			if in >= uint64(f.inputs) || usedIn[in] { // Data integrity: packed inputs cannot duplicate bound inputs.
				c.err = fmt.Errorf("invalid 7z packed stream index")
				return f
			}
			usedIn[in] = true
		}
	}
	return f
}

func archive7StreamsRead(c *archive7Cursor) archive7Streams {
	var s archive7Streams
	var seen [256]bool
	var previous byte
	for id := c.byte(); id != 0 && c.err == nil; id = c.byte() {
		if !c.property(&seen, id, "streams") {
			return s
		}
		// Format integrity: unpacked folders and substreams depend on earlier stream sections.
		if id < previous {
			c.err = fmt.Errorf("7z stream property %d is out of order", id)
			return s
		}
		if id == 8 && !seen[7] {
			c.err = fmt.Errorf("7z SubStreamsInfo requires UnpackInfo")
			return s
		}
		previous = id
		switch id {
		case 6: // PackInfo
			s.position = c.uint()
			n := c.count(c.uint())
			c.expect(9)
			for range n {
				s.packed = append(s.packed, c.uint())
			}
			id = c.byte()
			if id == 10 {
				c.digests(n)
				id = c.byte()
			}
			if id != 0 {
				c.err = fmt.Errorf("invalid 7z pack properties")
			}
		case 7: // UnpackInfo
			c.expect(11)
			n := c.count(c.uint())
			c.expect(0) // external folders are not part of this header
			for range n {
				s.folders = append(s.folders, archive7FolderRead(c))
			}
			c.expect(12)
			for i := range s.folders {
				for range s.folders[i].outputs {
					s.folders[i].sizes = append(s.folders[i].sizes, c.uint())
				}
			}
			id = c.byte()
			if id == 10 {
				for i, crc := range c.digests(n) {
					s.folders[i].crc = crc
				}
				id = c.byte()
			}
			if id != 0 {
				c.err = fmt.Errorf("invalid 7z unpack properties")
			}
		case 8:
			archive7Substreams(c, s.folders)
		default:
			c.err = fmt.Errorf("unsupported 7z stream property %d", id)
		}
	}
	for i := range s.folders {
		f := &s.folders[i]
		if f.subCount == 1 && len(f.subSizes) == 0 && len(f.sizes) != 0 {
			f.subSizes = []uint64{f.sizes[len(f.sizes)-1]}
		}
	}
	return s
}

func archive7Substreams(c *archive7Cursor, folders []archive7Folder) {
	id := c.byte()
	if id == 13 {
		for i := range folders {
			folders[i].subCount = c.count(c.uint())
		}
		id = c.byte()
	}
	if id == 9 {
		for i := range folders {
			f := &folders[i]
			if len(f.sizes) == 0 {
				c.err = fmt.Errorf("missing 7z folder size")
				return
			}
			left := f.sizes[len(f.sizes)-1]
			for j := 1; j < f.subCount; j++ {
				n := c.uint()
				if n > left {
					c.err = fmt.Errorf("7z substream exceeds folder size")
					return
				}
				f.subSizes = append(f.subSizes, n)
				left -= n
			}
			if f.subCount > 0 {
				f.subSizes = append(f.subSizes, left)
			}
		}
		id = c.byte()
	}
	if id == 10 {
		n := 0
		for _, f := range folders {
			if f.subCount != 1 || f.crc == nil {
				// Data integrity: the accumulated digest count must fit host indices.
				if f.subCount > math.MaxInt-n {
					c.err = fmt.Errorf("7z digest count exceeds addressable memory")
					return
				}
				n += f.subCount
			}
		}
		c.digests(n)
		id = c.byte()
	}
	if id != 0 {
		c.err = fmt.Errorf("invalid 7z substream properties")
	}
}

func archive7Decode(r io.ReaderAt, size int64, pos, packed, unpacked uint64, coder archive7Coder) ([]byte, error) {
	// Data integrity: all compressed header reads remain within this archive.
	if pos > uint64(size-32) || packed > uint64(size-32)-pos || unpacked > math.MaxInt64 {
		return nil, fmt.Errorf("7z encoded header outside file")
	}
	source := io.NewSectionReader(r, 32+int64(pos), int64(packed))
	var decoded io.Reader
	switch {
	case bytes.Equal(coder.id, []byte{0}):
		// Data integrity: Copy cannot change a header's stream length.
		if packed != unpacked {
			return nil, fmt.Errorf("7z Copy header lengths differ")
		}
		decoded = source
	case bytes.Equal(coder.id, []byte{3, 1, 1}):
		if len(coder.props) != 5 {
			return nil, fmt.Errorf("invalid 7z LZMA properties")
		}
		dict := uint64(binary.LittleEndian.Uint32(coder.props[1:]))
		return archive7DecodeLZMA(source, unpacked, dict, coder.props)
	case bytes.Equal(coder.id, []byte{0x21}):
		if len(coder.props) != 1 || coder.props[0] > 40 {
			return nil, fmt.Errorf("invalid 7z LZMA2 properties")
		}
		p := coder.props[0]
		dict := uint64(0xffffffff)
		if p < 40 {
			dict = uint64(2|p&1) << (p/2 + 11)
		}
		return archive7DecodeLZMA(source, unpacked, dict, nil)
	default:
		return nil, fmt.Errorf("unsupported 7z header coder %x", coder.id)
	}
	b, err := io.ReadAll(io.LimitReader(decoded, int64(unpacked)))
	if err != nil {
		return nil, fmt.Errorf("read 7z decoded header: %w", err)
	}
	if uint64(len(b)) != unpacked {
		return nil, io.ErrUnexpectedEOF
	}
	return b, nil
}

// Decode with a small dictionary first. Replay with a larger dictionary only
// after actual decoded output justifies its allocation. Unlike an eager decoder,
// a forged dictionary or unpacked-length field cannot allocate gigabytes before
// producing bytes. This does not restrict valid headers or their compression ratio.
func archive7DecodeLZMA(source *io.SectionReader, unpacked, requested uint64, props []byte) ([]byte, error) {
	requested = max(uint64(lzma.MinDictCap), min(requested, unpacked))
	dict := uint64(lzma.MinDictCap)
	for {
		if _, err := source.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("seek 7z encoded header: %w", err)
		}
		var decoded io.Reader
		var err error
		if props != nil {
			h := append([]byte{}, props...)
			binary.LittleEndian.PutUint32(h[1:], uint32(dict))
			h = binary.LittleEndian.AppendUint64(h, unpacked)
			decoded, err = lzma.NewReader(io.MultiReader(bytes.NewReader(h), source))
		} else {
			decoded, err = (lzma.Reader2Config{DictCap: int(dict)}).NewReader2(source)
		}
		if err != nil {
			return nil, fmt.Errorf("decode 7z header: %w", err)
		}
		b, err := io.ReadAll(io.LimitReader(decoded, int64(unpacked)))
		if err == nil && uint64(len(b)) == unpacked {
			var extra [1]byte
			n, endErr := decoded.Read(extra[:])
			// Data integrity: a forged unpacked length cannot hide decoded bytes
			// or a damaged end-of-stream marker after an otherwise valid header.
			if n != 0 || endErr != io.EOF {
				if endErr != nil {
					return nil, fmt.Errorf("finish 7z header: %w", endErr)
				}
				return nil, fmt.Errorf("7z decoded header exceeds declared size")
			}
			return b, nil
		}
		// Data integrity: grow only when the actual decoded history filled the
		// dictionary, and never beyond the declared format dictionary or host int.
		// The decoder reserves one maximum-length match in its output ring, so
		// a full ring may emit up to 273 fewer bytes than its dictionary capacity.
		const maxLZMAMatch = 273
		if uint64(len(b)) < dict-maxLZMAMatch || dict >= requested {
			if err != nil {
				return nil, fmt.Errorf("decode 7z header: %w", err)
			}
			return nil, io.ErrUnexpectedEOF
		}
		dict = min(requested, dict*2)
		if dict > uint64(math.MaxInt) {
			return nil, fmt.Errorf("7z dictionary exceeds addressable memory")
		}
	}
}

func archive7Files(c *archive7Cursor, s archive7Streams, a *protocol.FileArchiveDetails) error {
	n := c.uint()
	// Data integrity: every filename needs a UTF-16 terminator in this header.
	if n > uint64(c.Len()/2) {
		return fmt.Errorf("7z file count exceeds header length")
	}
	var entries []protocol.FileArchiveEntry
	var empty, emptyFile []bool
	var modified []*time.Time
	var modes []string
	var seen [256]bool
	emptyCount := 0
	for id := c.byte(); id != 0 && c.err == nil; id = c.byte() {
		if !c.property(&seen, id, "file") {
			return c.err
		}
		p := archive7Cursor{Reader: bytes.NewReader(c.take(c.uint()))}
		switch id {
		case 14:
			empty = p.bools(int(n), false)
			for _, v := range empty {
				if v {
					emptyCount++
				}
			}
		case 15, 16: // EmptyFile and Anti index only streams marked empty.
			// Format integrity: dependent bitsets cannot be interpreted before their index set.
			if !seen[14] {
				return fmt.Errorf("7z file property %d requires preceding EmptyStream", id)
			}
			bits := p.bools(emptyCount, false)
			if id == 15 {
				emptyFile = bits
			}
		case 17:
			p.expect(0)
			var units []uint16
			for p.Len() > 0 && p.err == nil {
				b := p.take(2)
				if p.err != nil {
					break
				}
				v := binary.LittleEndian.Uint16(b)
				if v == 0 {
					// Format integrity: one Name property must contain exactly one name per file.
					if uint64(len(entries)) >= n {
						return fmt.Errorf("7z filename count exceeds file count")
					}
					entries = append(entries, protocol.FileArchiveEntry{Name: string(utf16.Decode(units))})
					units = nil
				} else {
					units = append(units, v)
				}
			}
			if len(units) != 0 {
				return fmt.Errorf("unterminated 7z filename")
			}
		case 20, 21:
			defined := p.bools(int(n), true)
			p.expect(0)
			for _, ok := range defined {
				var t *time.Time
				var mode string
				if ok {
					if id == 20 {
						b := p.take(8)
						if p.err != nil {
							break
						}
						ticks := binary.LittleEndian.Uint64(b)
						const ticksPerSecond = 10000000
						const epochDelta = 11644473600
						t = archiveTime(time.Unix(int64(ticks/ticksPerSecond)-epochDelta, int64(ticks%ticksPerSecond)*100))
					} else {
						b := p.take(4)
						if p.err != nil {
							break
						}
						attr := binary.LittleEndian.Uint32(b)
						m := fs.FileMode(0o666)
						if attr&1 != 0 {
							m = 0o444
						}
						if attr&0x10 != 0 {
							m |= fs.ModeDir | 0o111
						}
						if attr&0x8000 != 0 {
							m = archive7UnixMode(attr >> 16)
						}
						mode = m.String()
					}
				}
				if id == 20 {
					modified = append(modified, t)
				} else {
					modes = append(modes, mode)
				}
			}
		default:
			// Unknown optional file properties are length-delimited by the format.
			p.take(uint64(p.Len()))
		}
		if p.err != nil {
			return p.err
		}
		if p.Len() != 0 {
			return fmt.Errorf("trailing 7z file property %d data", id)
		}
	}
	if c.err != nil {
		return c.err
	}
	if uint64(len(entries)) != n {
		return fmt.Errorf("7z filename count does not match file count")
	}
	// Format integrity: validate metadata dimensions before indexing by file or empty-stream number.
	if seen[14] && uint64(len(empty)) != n || seen[15] && len(emptyFile) != emptyCount || seen[20] && uint64(len(modified)) != n || seen[21] && uint64(len(modes)) != n {
		return fmt.Errorf("7z file property count does not match its index set")
	}
	var sizes []uint64
	var packed []*int64
	packIndex := 0
	for _, f := range s.folders {
		var total uint64
		for range f.packed {
			if packIndex >= len(s.packed) || s.packed[packIndex] > math.MaxInt64-total {
				return fmt.Errorf("invalid 7z packed stream sizes")
			}
			total += s.packed[packIndex]
			packIndex++
		}
		for _, sz := range f.subSizes {
			sizes = append(sizes, sz)
			// Solid streams have no per-entry compressed size. Do not invent one.
			var p *int64
			if len(f.subSizes) == 1 {
				v := int64(total)
				p = &v
			}
			packed = append(packed, p)
		}
	}
	stream, emptyIndex := 0, 0
	for i := range entries {
		e := &entries[i]
		if len(empty) != 0 && empty[i] {
			e.Directory = len(emptyFile) == 0 || !emptyFile[emptyIndex]
			emptyIndex++
		} else {
			if stream >= len(sizes) || sizes[stream] > math.MaxInt64 {
				return fmt.Errorf("invalid 7z entry stream size")
			}
			e.Size, e.CompressedSize = int64(sizes[stream]), packed[stream]
			stream++
		}
		if len(modified) != 0 {
			e.ModifiedAt = modified[i]
		}
		if len(modes) != 0 {
			e.Mode = modes[i]
		}
		if err := archiveAdd(a, *e); err != nil {
			return err
		}
	}
	if stream != len(sizes) || packIndex != len(s.packed) {
		return fmt.Errorf("7z stream count does not match entries")
	}
	return nil
}

func archive7UnixMode(m uint32) fs.FileMode {
	mode := fs.FileMode(m & 0o777)
	switch m & 0o170000 {
	case 0o040000:
		mode |= fs.ModeDir
	case 0o120000:
		mode |= fs.ModeSymlink
	case 0o010000:
		mode |= fs.ModeNamedPipe
	case 0o020000:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	case 0o060000:
		mode |= fs.ModeDevice
	case 0o140000:
		mode |= fs.ModeSocket
	}
	if m&0o4000 != 0 {
		mode |= fs.ModeSetuid
	}
	if m&0o2000 != 0 {
		mode |= fs.ModeSetgid
	}
	if m&0o1000 != 0 {
		mode |= fs.ModeSticky
	}
	return mode
}
