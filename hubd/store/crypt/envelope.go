package crypt

import (
	"errors"
	"fmt"
)

// KeyProvider is the envelope seam: it wraps the DEK under a key encryption key
// (KEK) it alone controls, and unwraps it back. The wrapped bytes sit on disk
// in the hub's data directory and are useless without the KEK.
//
// This is the one seam the platform slices fill. On Linux the KEK is rooted in
// the TPM (through systemd-creds); on macOS in the operator's login Keychain. Both plug in
// here, behind this interface, so the store and the recovery keyslot never see
// which platform they are on. The software provider below is the real,
// testable implementation this slice ships — a KEK held in memory or read from
// a file — not a mock: it exercises the same wrap/unwrap path a TPM will.
type KeyProvider interface {
	// Wrap seals a DEK under the provider's KEK.
	Wrap(dek []byte) ([]byte, error)
	// Unwrap opens a wrapped DEK. It fails loudly if the bytes were not sealed
	// by this provider's KEK.
	Unwrap(wrapped []byte) ([]byte, error)
}

// ErrUnwrap is a wrapped DEK that this provider's KEK cannot open: the wrong
// key, or bytes that were tampered with.
var ErrUnwrap = errors.New("crypt: cannot unwrap DEK with this key")

// SoftwareProvider wraps the DEK with a 256-bit KEK held in memory. It is the
// software root: real AEAD, real authentication, no hardware. The platform
// slices replace it with a TPM- or Keychain-rooted provider; every test in this
// package and every install without a hardware root uses it.
type SoftwareProvider struct {
	cipher *Cipher
}

// NewSoftwareProvider builds a provider from a 256-bit KEK.
func NewSoftwareProvider(kek []byte) (*SoftwareProvider, error) {
	c, err := NewCipher(kek)
	if err != nil {
		return nil, fmt.Errorf("software provider: %w", err)
	}

	return &SoftwareProvider{cipher: c}, nil
}

// Wrap seals the DEK under the KEK, using the same versioned column scheme.
func (p *SoftwareProvider) Wrap(dek []byte) ([]byte, error) {
	encoded, err := p.cipher.Encrypt(dek)
	if err != nil {
		return nil, fmt.Errorf("wrap DEK: %w", err)
	}

	return []byte(encoded), nil
}

// Unwrap opens a DEK the KEK sealed. A wrong or tampered wrap is ErrUnwrap.
func (p *SoftwareProvider) Unwrap(wrapped []byte) ([]byte, error) {
	dek, err := p.cipher.Decrypt(string(wrapped))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnwrap, err)
	}

	return dek, nil
}
