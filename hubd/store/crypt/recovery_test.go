package crypt

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRecoveryWrapUnwrap(t *testing.T) {
	dek, err := NewDEK()
	if err != nil {
		t.Fatalf("NewDEK: %v", err)
	}
	passphrase, err := GenerateRecoveryPassphrase()
	if err != nil {
		t.Fatalf("GenerateRecoveryPassphrase: %v", err)
	}

	blob, err := WrapRecovery(dek, passphrase)
	if err != nil {
		t.Fatalf("WrapRecovery: %v", err)
	}

	// The blob is non-secret and must not carry the DEK in the clear.
	if bytes.Contains([]byte(blob.Wrapped), dek) {
		t.Fatal("recovery blob leaks the DEK")
	}

	// Round-trip through its stored form.
	marshalled, err := blob.Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	parsed, err := ParseRecoveryBlob(marshalled)
	if err != nil {
		t.Fatalf("ParseRecoveryBlob: %v", err)
	}

	got, err := UnwrapRecovery(parsed, passphrase)
	if err != nil {
		t.Fatalf("UnwrapRecovery: %v", err)
	}
	if !bytes.Equal(got, dek) {
		t.Fatal("recovered DEK does not match")
	}
}

func TestRecoveryRejectsWrongPassphrase(t *testing.T) {
	dek, _ := NewDEK()
	right, _ := GenerateRecoveryPassphrase()
	wrong, _ := GenerateRecoveryPassphrase()

	blob, err := WrapRecovery(dek, right)
	if err != nil {
		t.Fatalf("WrapRecovery: %v", err)
	}

	if _, err := UnwrapRecovery(blob, wrong); !errors.Is(err, ErrRecovery) {
		t.Fatalf("wrong passphrase: got %v, want ErrRecovery", err)
	}
}

func TestRecoveryPassphraseNormalisation(t *testing.T) {
	dek, _ := NewDEK()
	passphrase, _ := GenerateRecoveryPassphrase()

	blob, err := WrapRecovery(dek, passphrase)
	if err != nil {
		t.Fatalf("WrapRecovery: %v", err)
	}

	// Typed back without the grouping dashes and in lower case, it still opens.
	messy := strings.ToLower(strings.ReplaceAll(passphrase, "-", ""))
	got, err := UnwrapRecovery(blob, messy)
	if err != nil {
		t.Fatalf("UnwrapRecovery with normalised input: %v", err)
	}
	if !bytes.Equal(got, dek) {
		t.Fatal("normalised passphrase did not recover the DEK")
	}
}

func TestGeneratePassphraseEntropy(t *testing.T) {
	// >=128 bits: 20 random bytes = 160 bits, encoded as base32 without padding.
	// Uniqueness across many draws is a weak proxy the generator is random.
	const n = 200
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		p, err := GenerateRecoveryPassphrase()
		if err != nil {
			t.Fatalf("GenerateRecoveryPassphrase: %v", err)
		}
		if _, dup := seen[p]; dup {
			t.Fatalf("passphrase repeated at iteration %d", i)
		}
		seen[p] = struct{}{}

		// 160 bits of base32 is 32 characters; grouped by eights that is at
		// least 128 bits of actual entropy carried.
		bare := strings.ReplaceAll(p, "-", "")
		if len(bare) < 26 { // 26 base32 chars ~= 130 bits
			t.Fatalf("passphrase %q carries too few characters (%d)", p, len(bare))
		}
	}
}
