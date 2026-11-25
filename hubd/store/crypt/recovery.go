package crypt

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// The recovery keyslot: a second, independent wrap of the DEK derived from a
// passphrase the operator keeps, so the DEK survives the loss of the platform
// root (a dead TPM, a migrated machine). It is the LUKS-keyslot pattern — two
// wraps of one key, either of which opens it.

// Argon2id parameters, at the OWASP baseline for the id variant: 19 MiB of
// memory, 2 iterations, 1 lane. These are the recommended minimum for
// interactive use, and recovery is interactive — the operator types the
// passphrase once, by hand, at the console. The parameters are stored in the
// blob rather than assumed, so a later hardening can raise them without
// stranding blobs written under the old cost.
const (
	argonMemoryKiB uint32 = 19 * 1024
	argonTime      uint32 = 2
	argonThreads   uint8  = 1
	argonKeyLen    uint32 = DEKSize
	argonSaltLen          = 16
)

// recoveryEntropyBytes is 160 bits, comfortably above the 128-bit floor the
// design sets for the recovery passphrase.
const recoveryEntropyBytes = 20

// RecoveryBlob is the non-secret record stored in the hub's data directory from which
// the DEK can be recovered given the passphrase, and nothing without it. Every
// field is safe to keep in the clear: the salt and parameters are inputs to the
// KDF, and the wrapped DEK is ciphertext.
type RecoveryBlob struct {
	// Salt is the per-install Argon2id salt.
	Salt []byte `json:"salt"`
	// Memory, Time and Threads are the Argon2id cost this blob was written with,
	// stored so a change to the defaults does not strand it.
	Memory  uint32 `json:"memory"`
	Time    uint32 `json:"time"`
	Threads uint8  `json:"threads"`
	// Wrapped is the DEK sealed under the recovery-KEK, as the versioned column
	// blob Cipher writes.
	Wrapped string `json:"wrapped"`
}

// ErrRecovery is a passphrase that does not open this blob, or a blob that has
// been tampered with.
var ErrRecovery = errors.New("crypt: recovery passphrase does not open this blob")

// GenerateRecoveryPassphrase draws at least 128 bits of entropy from
// crypto/rand and formats it as a grouped, unpadded RFC 4648 base32 string —
// dash-separated groups of eight characters. It is shown to the operator once
// and typed back at recovery; the grouping is there to be copied and read
// aloud, not to add entropy, and UnwrapRecovery normalises the dashes and case
// back out before deriving the key.
func GenerateRecoveryPassphrase() (string, error) {
	raw := make([]byte, recoveryEntropyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("crypt: generate recovery passphrase: %w", err)
	}

	encoded := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)

	var groups []string
	for i := 0; i < len(encoded); i += 8 {
		end := min(i+8, len(encoded))
		groups = append(groups, encoded[i:end])
	}

	return strings.Join(groups, "-"), nil
}

// deriveRecoveryKEK runs Argon2id over the passphrase. Dashes and case are
// normalised out first, so a passphrase read back with the grouping dropped or
// the case changed still derives the same key.
func deriveRecoveryKEK(passphrase string, salt []byte, memory, time uint32, threads uint8) []byte {
	normalised := strings.ToUpper(strings.ReplaceAll(passphrase, "-", ""))

	return argon2.IDKey([]byte(normalised), salt, time, memory, threads, argonKeyLen)
}

// WrapRecovery derives a recovery-KEK from the passphrase and seals the DEK
// under it, returning the non-secret blob to store in the hub's data directory.
func WrapRecovery(dek []byte, passphrase string) (RecoveryBlob, error) {
	if len(dek) != DEKSize {
		return RecoveryBlob{}, fmt.Errorf("crypt: DEK must be %d bytes, got %d", DEKSize, len(dek))
	}

	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return RecoveryBlob{}, fmt.Errorf("crypt: recovery salt: %w", err)
	}

	kek := deriveRecoveryKEK(passphrase, salt, argonMemoryKiB, argonTime, argonThreads)

	cipher, err := NewCipher(kek)
	if err != nil {
		return RecoveryBlob{}, fmt.Errorf("crypt: recovery cipher: %w", err)
	}

	wrapped, err := cipher.Encrypt(dek)
	if err != nil {
		return RecoveryBlob{}, fmt.Errorf("crypt: wrap DEK for recovery: %w", err)
	}

	return RecoveryBlob{
		Salt:    salt,
		Memory:  argonMemoryKiB,
		Time:    argonTime,
		Threads: argonThreads,
		Wrapped: wrapped,
	}, nil
}

// UnwrapRecovery re-derives the recovery-KEK from the passphrase and the blob's
// stored parameters and opens the DEK. A wrong passphrase is ErrRecovery.
func UnwrapRecovery(blob RecoveryBlob, passphrase string) ([]byte, error) {
	kek := deriveRecoveryKEK(passphrase, blob.Salt, blob.Memory, blob.Time, blob.Threads)

	cipher, err := NewCipher(kek)
	if err != nil {
		return nil, fmt.Errorf("crypt: recovery cipher: %w", err)
	}

	dek, err := cipher.Decrypt(blob.Wrapped)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRecovery, err)
	}

	return dek, nil
}

// Marshal renders the blob as the JSON that sits in the hub's data directory.
func (b RecoveryBlob) Marshal() ([]byte, error) {
	out, err := json.Marshal(b)
	if err != nil {
		return nil, fmt.Errorf("crypt: marshal recovery blob: %w", err)
	}

	return out, nil
}

// ParseRecoveryBlob reads a blob back from its JSON.
func ParseRecoveryBlob(data []byte) (RecoveryBlob, error) {
	var b RecoveryBlob
	if err := json.Unmarshal(data, &b); err != nil {
		return RecoveryBlob{}, fmt.Errorf("crypt: parse recovery blob: %w", err)
	}

	return b, nil
}
