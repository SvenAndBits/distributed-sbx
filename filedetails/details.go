package filedetails

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// ParserVersion changes when stored details must be recomputed.
const ParserVersion = 2

const DefaultCapBytes int64 = 32 << 20

const sniffSize int64 = 512

const tarHeaderSize = 512

// Parse detects content by signature. name is available to container parsers but
// never makes unsupported bytes a supported format. cap limits whole-file previews.
// Malformed supported content returns an error; unknown content returns other.
func Parse(r io.ReaderAt, size int64, name string, capBytes int64) (protocol.FileDetails, error) {
	// Caller validation: a nonpositive cap cannot represent a preview policy.
	if r == nil || size < 0 || capBytes <= 0 {
		return protocol.FileDetails{}, fmt.Errorf("file details require a reader, nonnegative size and positive cap")
	}
	header, err := ReadBytes(r, size, 0, min(size, sniffSize))
	if err != nil {
		return protocol.FileDetails{}, err
	}
	format, mime := imageSignature(header)
	if format == "" {
		if bytes.HasPrefix(header, pdfMagic) {
			return parsePDF(header)
		}
		if len(header) >= 8 {
			switch string(header[4:8]) {
			case "ftyp", "moov", "wide", "free", "skip", "mdat":
				// Legacy QuickTime may put padding or media before moov. The ISO
				// parser walks validated box headers and skips payloads by offset.
				return parseISO(r, size, name, capBytes)
			}
		}
		if bytes.HasPrefix(header, []byte("\x1a\x45\xdf\xa3")) {
			return parseMatroska(r, size, name, capBytes)
		}
		if audio, _ := audioSignature(header); audio != "" {
			return parseAudio(r, size, audio, capBytes)
		}
		if archive := archiveSignature(header); archive != "" {
			return parseArchive(r, size, archive, capBytes)
		}
	}
	var imageOffset int64
	if format == "" && mayBeXML(header) {
		var svg bool
		imageOffset, svg, err = svgOffset(r, size)
		if err != nil {
			return protocol.FileDetails{}, err
		}
		if svg {
			format, mime = "svg", "image/svg+xml"
		}
	}
	if format == "" {
		return protocol.FileDetails{Kind: protocol.FileKindOther, Status: protocol.FileDetailsReady}, nil
	}
	d := protocol.FileDetails{Kind: protocol.FileKindImage, Status: protocol.FileDetailsReady, Format: format, MIMEType: mime}
	// Preview policy: images need a whole-file download to display.
	if size > capBytes {
		d.Status = protocol.FileDetailsOverCap
		d.CapBytes = capBytes
		return d, nil
	}
	d.Image, err = parseImage(io.NewSectionReader(r, imageOffset, size-imageOffset), size-imageOffset, format)
	if err != nil {
		return protocol.FileDetails{}, fmt.Errorf("parse %s details: %w", format, err)
	}
	return d, nil
}

func imageSignature(b []byte) (string, string) {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png", "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "jpeg", "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "gif", "image/gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "webp", "image/webp"
	case bytes.HasPrefix(b, []byte("BM")):
		return "bmp", "image/bmp"
	case bytes.HasPrefix(b, []byte("II\x2a\x00")), bytes.HasPrefix(b, []byte("MM\x00\x2a")):
		return "tiff", "image/tiff"
	}
	return "", ""
}

func archiveSignature(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("PK\x03\x04")), bytes.HasPrefix(b, []byte("PK\x05\x06")),
		bytes.HasPrefix(b, []byte("PK\x06\x06")), bytes.HasPrefix(b, []byte("PK\x07\x08")):
		return "zip"
	case bytes.HasPrefix(b, []byte("7z\xbc\xaf\x27\x1c")):
		return "7z"
	case bytes.HasPrefix(b, []byte("Rar!\x1a\x07\x00")), bytes.HasPrefix(b, []byte("Rar!\x1a\x07\x01\x00")):
		return "rar"
	case bytes.HasPrefix(b, []byte("\x1f\x8b\x08")):
		return "tar.gz"
	case len(b) == tarHeaderSize:
		// Format validation: legacy tar has no magic. Require a valid header
		// checksum (or its zero-filled end marker), not a filename suffix.
		_, err := tar.NewReader(bytes.NewReader(b)).Next()
		if err == nil || (err == io.EOF && bytes.Equal(b, make([]byte, tarHeaderSize))) {
			return "tar"
		}
	}
	return ""
}
