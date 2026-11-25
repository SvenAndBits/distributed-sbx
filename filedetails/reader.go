// Package filedetails parses file metadata using bounded random access reads.
package filedetails

import (
	"fmt"
	"io"
)

// MaxReadSize bounds a single parser allocation. Large payloads are skipped or
// streamed through Section rather than allocated from an untrusted length.
const MaxReadSize int64 = 1 << 20

// Section validates an untrusted file range before constructing a reader.
func Section(r io.ReaderAt, size, offset, length int64) (*io.SectionReader, error) {
	// Caller validation: subtraction avoids overflow from an untrusted offset/length.
	if r == nil || size < 0 || offset < 0 || length < 0 || offset > size || length > size-offset {
		return nil, fmt.Errorf("file range outside size %d: offset %d, length %d", size, offset, length)
	}
	return io.NewSectionReader(r, offset, length), nil
}

// ReadBytes reads an exact, bounded range. Short reads are errors, including a
// source that changed after its size was obtained.
func ReadBytes(r io.ReaderAt, size, offset, length int64) ([]byte, error) {
	// Caller validation: do not allocate lengths supplied by malformed headers.
	if length > MaxReadSize {
		return nil, fmt.Errorf("file read exceeds %d bytes", MaxReadSize)
	}
	s, err := Section(r, size, offset, length)
	if err != nil {
		return nil, err
	}
	b := make([]byte, int(length))
	if _, err := io.ReadFull(s, b); err != nil {
		return nil, fmt.Errorf("read file metadata: %w", err)
	}
	return b, nil
}
