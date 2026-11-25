package vm

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// upstreamCertificateBundle validates the node service's explicit upstream trust.
// The runtime may already be running with older environment values, so every
// intercepted boot supplies the current bundle through its SDK configuration.
func upstreamCertificateBundle() (string, error) {
	configured := os.Getenv("SSL_CERT_FILE")
	if configured == "" {
		return "", nil
	}
	file, err := filepath.Abs(configured)
	if err != nil {
		return "", fmt.Errorf("resolve SSL_CERT_FILE: %w", err)
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", fmt.Errorf("read SSL_CERT_FILE: %w", err)
	}
	// Configuration validation: a trust bundle must be a readable regular file,
	// not a directory or a pipe that can stall preparation waiting for input.
	if !info.Mode().IsRegular() {
		return "", errors.New("SSL_CERT_FILE must name a regular PEM certificate bundle")
	}
	encoded, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read SSL_CERT_FILE: %w", err)
	}
	certificates := 0
	for len(encoded) > 0 {
		block, rest := pem.Decode(encoded)
		if block == nil {
			// PEM permits descriptive text outside blocks, but a damaged block
			// is not a request to ignore configured trust or use unverified TLS.
			if bytes.Contains(encoded, []byte("-----BEGIN")) {
				return "", errors.New("SSL_CERT_FILE contains malformed PEM")
			}
			break
		}
		if block.Type != "CERTIFICATE" {
			return "", errors.New("SSL_CERT_FILE must contain certificate PEM blocks")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return "", fmt.Errorf("SSL_CERT_FILE contains an invalid certificate: %w", err)
		}
		certificates++
		encoded = rest
	}
	if certificates == 0 {
		return "", errors.New("SSL_CERT_FILE contains no PEM certificates")
	}
	return file, nil
}
