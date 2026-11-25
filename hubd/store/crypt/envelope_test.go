package crypt

import (
	"bytes"
	"errors"
	"testing"
)

func TestSoftwareProviderWrapUnwrap(t *testing.T) {
	kek, err := NewDEK()
	if err != nil {
		t.Fatalf("NewDEK (kek): %v", err)
	}
	provider, err := NewSoftwareProvider(kek)
	if err != nil {
		t.Fatalf("NewSoftwareProvider: %v", err)
	}

	dek, err := NewDEK()
	if err != nil {
		t.Fatalf("NewDEK (dek): %v", err)
	}

	wrapped, err := provider.Wrap(dek)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	if bytes.Contains(wrapped, dek) {
		t.Fatal("wrapped DEK contains the plaintext DEK")
	}

	got, err := provider.Unwrap(wrapped)
	if err != nil {
		t.Fatalf("Unwrap: %v", err)
	}
	if !bytes.Equal(got, dek) {
		t.Fatal("unwrapped DEK does not match")
	}
}

func TestSoftwareProviderRejectsWrongKEK(t *testing.T) {
	kek1, _ := NewDEK()
	kek2, _ := NewDEK()
	p1, _ := NewSoftwareProvider(kek1)
	p2, _ := NewSoftwareProvider(kek2)

	dek, _ := NewDEK()
	wrapped, err := p1.Wrap(dek)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}

	if _, err := p2.Unwrap(wrapped); !errors.Is(err, ErrUnwrap) {
		t.Fatalf("wrong KEK: got %v, want ErrUnwrap", err)
	}
}
