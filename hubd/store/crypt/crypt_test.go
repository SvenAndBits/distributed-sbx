package crypt

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDEKFile(t *testing.T) {
	dek, err := NewDEK()
	if err != nil {
		t.Fatalf("NewDEK: %v", err)
	}
	path := filepath.Join(t.TempDir(), "hub-dek")
	if err := os.WriteFile(path, dek, 0o600); err != nil {
		t.Fatalf("write DEK file: %v", err)
	}

	cipher, err := LoadDEKFile(path)
	if err != nil {
		t.Fatalf("LoadDEKFile: %v", err)
	}

	// The loaded cipher is the same key: what one seals, a cipher built straight
	// from the DEK opens.
	sealed, err := cipher.Encrypt([]byte("secret"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	direct, err := NewCipher(dek)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	got, err := direct.Decrypt(sealed)
	if err != nil || string(got) != "secret" {
		t.Fatalf("loaded cipher used a different key: got %q err %v", got, err)
	}
}

func TestLoadDEKFileRejectsWrongSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub-dek")
	if err := os.WriteFile(path, []byte("too short"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := LoadDEKFile(path); err == nil {
		t.Fatal("LoadDEKFile accepted a key of the wrong size")
	}
}

func TestLoadDEKFileMissing(t *testing.T) {
	if _, err := LoadDEKFile(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("LoadDEKFile accepted a missing file")
	}
}

func newTestCipher(t *testing.T) *Cipher {
	t.Helper()

	dek, err := NewDEK()
	if err != nil {
		t.Fatalf("NewDEK: %v", err)
	}
	if len(dek) != DEKSize {
		t.Fatalf("DEK is %d bytes, want %d", len(dek), DEKSize)
	}

	c, err := NewCipher(dek)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	return c
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	c := newTestCipher(t)

	for _, plaintext := range [][]byte{
		[]byte(""),
		[]byte("ghp_a_github_token"),
		[]byte("-----BEGIN PGP PRIVATE KEY BLOCK-----\n...\n"),
		bytes.Repeat([]byte{0x00}, 4096),
	} {
		encoded, err := c.Encrypt(plaintext)
		if err != nil {
			t.Fatalf("Encrypt: %v", err)
		}

		got, err := c.Decrypt(encoded)
		if err != nil {
			t.Fatalf("Decrypt: %v", err)
		}
		if !bytes.Equal(got, plaintext) {
			t.Fatalf("round-trip mismatch: got %q, want %q", got, plaintext)
		}
	}
}

func TestDecryptRejectsTamper(t *testing.T) {
	c := newTestCipher(t)

	encoded, err := c.Encrypt([]byte("secret"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	blob, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Flip a bit in the ciphertext (past the marker and the 24-byte nonce).
	tampered := bytes.Clone(blob)
	tampered[len(tampered)-1] ^= 0x01

	if _, err := c.Decrypt(base64.StdEncoding.EncodeToString(tampered)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("tampered ciphertext: got %v, want ErrMalformed", err)
	}

	// A blob sealed under a different key must not open.
	other := newTestCipher(t)
	if _, err := other.Decrypt(encoded); !errors.Is(err, ErrMalformed) {
		t.Fatalf("wrong key: got %v, want ErrMalformed", err)
	}
}

func TestDecryptRejectsUnknownVersion(t *testing.T) {
	c := newTestCipher(t)

	encoded, err := c.Encrypt([]byte("secret"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	blob, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	blob[0] = 0x02 // a version this scheme never wrote

	_, err = c.Decrypt(base64.StdEncoding.EncodeToString(blob))
	if !errors.Is(err, ErrUnknownVersion) {
		t.Fatalf("unknown version: got %v, want ErrUnknownVersion", err)
	}
}

func TestNonceUniquePerCall(t *testing.T) {
	c := newTestCipher(t)

	const n = 500
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		encoded, err := c.Encrypt([]byte("same plaintext"))
		if err != nil {
			t.Fatalf("Encrypt: %v", err)
		}
		blob, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}

		nonce := string(blob[1 : 1+24])
		if _, dup := seen[nonce]; dup {
			t.Fatalf("nonce reused at iteration %d", i)
		}
		seen[nonce] = struct{}{}
	}
}

func TestNewCipherRejectsWrongKeySize(t *testing.T) {
	if _, err := NewCipher(make([]byte, 16)); err == nil {
		t.Fatal("NewCipher accepted a 16-byte key")
	}
}
