package filedetails

import (
	"bytes"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

var pdfMagic = []byte("%PDF-")

// parsePDF reads the version from the %PDF-<major>.<minor> header. PDFs have no
// whole-file cap: the hub reads them with range requests.
func parsePDF(header []byte) (protocol.FileDetails, error) {
	v := header[len(pdfMagic):]
	end := 0
	for end < len(v) && (v[end] >= '0' && v[end] <= '9' || v[end] == '.') {
		end++
	}
	version := v[:end]
	// Format validation: the version is one digit, a dot, then one or more digits.
	if len(version) < 3 || version[0] < '0' || version[0] > '9' || version[1] != '.' || bytes.IndexByte(version[2:], '.') >= 0 {
		return protocol.FileDetails{}, fmt.Errorf("parse pdf details: header has no valid version")
	}
	return protocol.FileDetails{
		Kind:     protocol.FileKindDocument,
		Status:   protocol.FileDetailsReady,
		Format:   "pdf",
		MIMEType: "application/pdf",
		Document: &protocol.FileDocumentDetails{Version: string(version)},
	}, nil
}
