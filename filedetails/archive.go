package filedetails

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/nwaples/rardecode/v2"
)

// parseArchive lists metadata only; it never opens an archive entry.
func parseArchive(r io.ReaderAt, size int64, format string, capBytes int64) (protocol.FileDetails, error) {
	d := protocol.FileDetails{Kind: protocol.FileKindArchive, Status: protocol.FileDetailsReady, Format: format}
	// Caller validation: keep invalid ranges and preview policies out of decoders.
	if r == nil || size < 0 || capBytes <= 0 {
		return d, fmt.Errorf("archive details require a reader, nonnegative size and positive cap")
	}
	// Preview policy: compressed tar must scan its payload; refuse before any read.
	if format == "tar.gz" && size > capBytes {
		d.Status, d.CapBytes = protocol.FileDetailsOverCap, capBytes
		d.MIMEType = "application/gzip"
		return d, nil
	}
	a := &protocol.FileArchiveDetails{Entries: []protocol.FileArchiveEntry{}}
	var err error
	switch format {
	case "zip":
		d.MIMEType = "application/zip"
		err = archiveZIP(r, size, a)
	case "tar":
		d.MIMEType = "application/x-tar"
		err = archiveTar(io.NewSectionReader(r, 0, size), a)
	case "tar.gz":
		d.MIMEType = "application/gzip"
		var gz *gzip.Reader
		gz, err = gzip.NewReader(io.NewSectionReader(r, 0, size))
		if err == nil {
			err = archiveTar(gz, a)
			// Read the trailer as well: a complete tar may precede a damaged gzip checksum.
			if err == nil {
				_, err = io.Copy(io.Discard, gz)
			}
			err = errors.Join(err, gz.Close())
		}
	case "7z":
		d.MIMEType = "application/x-7z-compressed"
		err = archive7z(r, size, a)
	case "rar":
		d.MIMEType = "application/vnd.rar"
		err = archiveRAR(r, size, a)
	default:
		err = fmt.Errorf("unsupported archive format %q", format)
	}
	if err != nil {
		return d, fmt.Errorf("parse %s details: %w", format, err)
	}
	d.Archive = a
	return d, nil
}

func archiveAdd(a *protocol.FileArchiveDetails, e protocol.FileArchiveEntry) error {
	// Data integrity: archive sizes and totals must fit the signed wire fields.
	if e.Size < 0 || e.Size > math.MaxInt64-a.TotalSize {
		return fmt.Errorf("archive size exceeds %d bytes", int64(math.MaxInt64))
	}
	if e.CompressedSize != nil {
		if a.CompressedSize == nil {
			a.CompressedSize = new(int64)
		}
		// Data integrity: reject negative packed sizes and overflowing totals.
		if *e.CompressedSize < 0 || *e.CompressedSize > math.MaxInt64-*a.CompressedSize {
			return fmt.Errorf("archive compressed size exceeds %d bytes", int64(math.MaxInt64))
		}
		*a.CompressedSize += *e.CompressedSize
	}
	a.TotalSize += e.Size
	a.Entries = append(a.Entries, e)
	return nil
}

func archiveTime(t time.Time) *time.Time {
	if t.IsZero() { // Metadata presence: absent timestamps stay absent.
		return nil
	}
	t = t.UTC()
	return &t
}

func archiveZIP(r io.ReaderAt, size int64, a *protocol.FileArchiveDetails) error {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return fmt.Errorf("read ZIP directory: %w", err)
	}
	a.CompressedSize = new(int64)
	for _, f := range z.File {
		// Data integrity: ZIP64 sizes are unsigned; the wire fields are signed.
		if f.UncompressedSize64 > math.MaxInt64 || f.CompressedSize64 > math.MaxInt64 {
			return fmt.Errorf("ZIP entry size exceeds %d bytes", int64(math.MaxInt64))
		}
		packed := int64(f.CompressedSize64)
		if err := archiveAdd(a, protocol.FileArchiveEntry{
			Name: f.Name, Size: int64(f.UncompressedSize64), CompressedSize: &packed,
			ModifiedAt: archiveTime(f.Modified), Mode: f.Mode().String(), Directory: f.FileInfo().IsDir(),
		}); err != nil {
			return err
		}
	}
	return nil
}

func archiveTar(r io.Reader, a *protocol.FileArchiveDetails) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}
		if err := archiveAdd(a, protocol.FileArchiveEntry{
			Name: h.Name, Size: h.Size, ModifiedAt: archiveTime(h.ModTime),
			Mode: h.FileInfo().Mode().String(), Directory: h.FileInfo().IsDir(),
		}); err != nil {
			return err
		}
	}
}

// RAR's List API skips packed data and does not initialize entry decompressors.
// Its filesystem is confined to this reader: split volumes cannot open host files.
func archiveRAR(r io.ReaderAt, size int64, a *protocol.FileArchiveDetails) error {
	files, err := rardecode.List("archive.rar", rardecode.FileSystem(archiveRARFS{r, size}))
	if err != nil {
		return fmt.Errorf("read RAR headers: %w", err)
	}
	a.CompressedSize = new(int64)
	for _, f := range files {
		// Metadata integrity: the wire size is not optional, so unknown sizes cannot be invented.
		if f.UnKnownSize {
			return fmt.Errorf("RAR entry %q has no unpacked size", f.Name)
		}
		packed := f.PackedSize
		if err := archiveAdd(a, protocol.FileArchiveEntry{
			Name: f.Name, Size: f.UnPackedSize, CompressedSize: &packed,
			ModifiedAt: archiveTime(f.ModificationTime), Mode: f.Mode().String(), Directory: f.IsDir,
		}); err != nil {
			return err
		}
	}
	return nil
}

type archiveRARFS struct {
	r    io.ReaderAt
	size int64
}

func (f archiveRARFS) Open(name string) (fs.File, error) {
	// Caller validation: only this archive exists, never another volume or a host path.
	if name != "archive.rar" {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return archiveRARFile{io.NewSectionReader(f.r, 0, f.size)}, nil
}

type archiveRARFile struct{ *io.SectionReader }

func (f archiveRARFile) Seek(offset int64, whence int) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		var err error
		base, err = f.SectionReader.Seek(0, io.SeekCurrent)
		if err != nil {
			return 0, fmt.Errorf("locate RAR header: %w", err)
		}
	case io.SeekEnd:
		base = f.Size()
	default:
		return 0, fmt.Errorf("invalid RAR seek origin %d", whence)
	}
	// Data integrity: skipping a forged packed size cannot seek outside the file
	// and turn a truncated data block into a successful end of archive.
	if offset < -base || offset > f.Size()-base {
		return 0, fmt.Errorf("RAR data outside file: %w", io.ErrUnexpectedEOF)
	}
	pos, err := f.SectionReader.Seek(base+offset, io.SeekStart)
	if err != nil {
		return 0, fmt.Errorf("seek RAR header: %w", err)
	}
	return pos, nil
}

func (archiveRARFile) Close() error                 { return nil }
func (f archiveRARFile) Stat() (fs.FileInfo, error) { return archiveRARInfo{f.Size()}, nil }

type archiveRARInfo struct{ size int64 }

func (archiveRARInfo) Name() string       { return "archive.rar" }
func (f archiveRARInfo) Size() int64      { return f.size }
func (archiveRARInfo) Mode() fs.FileMode  { return 0o400 }
func (archiveRARInfo) ModTime() time.Time { return time.Time{} }
func (archiveRARInfo) IsDir() bool        { return false }
func (archiveRARInfo) Sys() interface{}   { return nil }
