// Package crypt is the hub's encryption-at-rest core: the column cipher that
// seals the three secrets the hub keeps, the envelope seam that yields the data
// encryption key, and the recovery keyslot that wraps that key a second,
// independent time.
//
// It knows nothing about SQLite, the platform, or where the key comes from. It
// is handed a 256-bit data encryption key (DEK) and turns plaintext into a
// self-describing blob and back. Rooting that key to a TPM or the macOS Keychain
// is a later slice's job, reached through the KeyProvider seam below; this
// package is the crypto those slices plug into, and the software provider it
// ships with is the one real seam they replace.
//
// The stored blob is `version || nonce || ciphertext`, base64-encoded so it
// sits in the TEXT columns the secrets already live in. The one-byte version
// marker is bound into the AEAD as additional data, so a blob cannot be
// replayed under a scheme it was not written for, and a future rotation is told
// apart from this one without guessing.
package crypt

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"

	"golang.org/x/crypto/chacha20poly1305"
)

// DEKSize is the length of a data encryption key: 256 bits.
const DEKSize = chacha20poly1305.KeySize

// algoV1 is the one algorithm-and-version marker this scheme writes and the
// only one it accepts: XChaCha20-Poly1305 with a random 192-bit nonce. A blob
// that starts with any other byte was written by a scheme this hub does not
// know, and is refused rather than guessed at.
const algoV1 byte = 0x01

// ErrUnknownVersion is a stored blob whose leading marker is not one this hub
// wrote. It is loud on purpose: a value sealed by a newer scheme must not be
// silently mistaken for corruption or plaintext.
var ErrUnknownVersion = errors.New("crypt: unknown algorithm/version marker")

// ErrMalformed is a stored blob too short to hold a marker and a nonce, or that
// failed authentication. Both mean the same to a caller: this is not a value
// this key can open.
var ErrMalformed = errors.New("crypt: malformed or tampered ciphertext")

// Cipher seals and opens the secret columns under one DEK. It is safe for
// concurrent use: the underlying AEAD is, and a fresh nonce is drawn per call.
type Cipher struct {
	aead interface {
		Seal(dst, nonce, plaintext, additionalData []byte) []byte
		Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error)
		NonceSize() int
	}
}

// NewCipher builds a column cipher from a 256-bit DEK.
func NewCipher(dek []byte) (*Cipher, error) {
	if len(dek) != DEKSize {
		return nil, fmt.Errorf("crypt: DEK must be %d bytes, got %d", DEKSize, len(dek))
	}

	aead, err := chacha20poly1305.NewX(dek)
	if err != nil {
		return nil, fmt.Errorf("crypt: build cipher: %w", err)
	}

	return &Cipher{aead: aead}, nil
}

// LoadDEKFile reads a plaintext data encryption key from a file and builds the
// column cipher from it. This is the hub's runtime path: on Linux systemd
// unseals the DEK through the TPM and places it at
// `$CREDENTIALS_DIRECTORY/hub-dek`, and the hub reads that plaintext file — it
// makes no TPM call and holds no KEK. The wrapping and unwrapping live in setup
// and in the recovery keyslot, not here. A file that is not exactly 256 bits is
// refused rather than padded or truncated.
func LoadDEKFile(path string) (*Cipher, error) {
	dek, err := os.ReadFile(path) //nolint:gosec // the path is operator configuration, not caller input
	if err != nil {
		return nil, fmt.Errorf("read DEK file %s: %w", path, err)
	}
	if len(dek) != DEKSize {
		return nil, fmt.Errorf("DEK file %s is %d bytes, want %d", path, len(dek), DEKSize)
	}

	return NewCipher(dek)
}

// NewDEK draws a fresh 256-bit data encryption key from crypto/rand.
func NewDEK() ([]byte, error) {
	dek := make([]byte, DEKSize)
	if _, err := rand.Read(dek); err != nil {
		return nil, fmt.Errorf("crypt: generate DEK: %w", err)
	}

	return dek, nil
}

// Encrypt seals plaintext and returns the base64 of `version || nonce ||
// ciphertext`. The version marker is the AEAD's additional data, so it is
// authenticated even though it is not itself secret.
func (c *Cipher) Encrypt(plaintext []byte) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("crypt: nonce: %w", err)
	}

	marker := []byte{algoV1}
	blob := make([]byte, 0, 1+len(nonce)+len(plaintext)+chacha20poly1305.Overhead)
	blob = append(blob, marker...)
	blob = append(blob, nonce...)
	blob = c.aead.Seal(blob, nonce, plaintext, marker)

	return base64.StdEncoding.EncodeToString(blob), nil
}

// Decrypt reverses Encrypt. It rejects a blob whose marker it does not know
// before it tries the key, and reports authentication failure — a tampered
// nonce, ciphertext or marker — as ErrMalformed.
func (c *Cipher) Decrypt(encoded string) ([]byte, error) {
	blob, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("crypt: decode: %w", err)
	}

	if len(blob) < 1 {
		return nil, ErrMalformed
	}
	if blob[0] != algoV1 {
		return nil, fmt.Errorf("%w: 0x%02x", ErrUnknownVersion, blob[0])
	}

	nonceSize := c.aead.NonceSize()
	if len(blob) < 1+nonceSize {
		return nil, ErrMalformed
	}

	marker := blob[:1]
	nonce := blob[1 : 1+nonceSize]
	ciphertext := blob[1+nonceSize:]

	plaintext, err := c.aead.Open(nil, nonce, ciphertext, marker)
	if err != nil {
		return nil, ErrMalformed
	}

	return plaintext, nil
}
