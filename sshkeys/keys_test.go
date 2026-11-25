package sshkeys

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func TestSSHImportAndSignAlgorithms(t *testing.T) {
	t.Parallel()
	_, edPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaPrivate, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ec256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		raw    crypto.PrivateKey
		flags  agent.SignatureFlags
		format string
	}{
		{"ed25519", edPrivate, 0, ssh.KeyAlgoED25519},
		{"rsa256", rsaPrivate, agent.SignatureFlagRsaSha256, ssh.KeyAlgoRSASHA256},
		{"rsa512", rsaPrivate, agent.SignatureFlagRsaSha512, ssh.KeyAlgoRSASHA512},
		{"ecdsa256", ec256, 0, ssh.KeyAlgoECDSA256},
		{"ecdsa384", ec384, 0, ssh.KeyAlgoECDSA384},
		{"ecdsa521", ec521, 0, ssh.KeyAlgoECDSA521},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block, err := ssh.MarshalPrivateKey(tc.raw, "this-comment-is-not-an-email")
			if err != nil {
				t.Fatal(err)
			}
			var passphrase []byte
			if tc.name == "rsa256" || tc.name == "ecdsa256" {
				passphrase = []byte("discard this passphrase")
				block, err = ssh.MarshalPrivateKeyWithPassphrase(tc.raw, "discard this comment", passphrase)
				if err != nil {
					t.Fatal(err)
				}
			}
			material, metadata, err := Import(pem.EncodeToMemory(block), passphrase)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(metadata.PublicKey, "this-comment") || metadata.ID != "" || metadata.Label != "" {
				t.Fatalf("import inferred metadata: %+v", metadata)
			}
			signer, err := ssh.ParsePrivateKey(material)
			if err != nil {
				t.Fatal(err)
			}
			payload := []byte("real agent payload")
			signature, err := Sign(signer, payload, tc.flags)
			if err != nil {
				t.Fatal(err)
			}
			if signature.Format != tc.format {
				t.Fatalf("format = %s", signature.Format)
			}
			public, err := PublicKey(metadata.PublicKey + " comment ignored")
			if err != nil {
				t.Fatal(err)
			}
			if err := public.Verify(payload, signature); err != nil {
				t.Fatal(err)
			}
			if metadata.Fingerprint != ssh.FingerprintSHA256(public) {
				t.Fatal("wrong fingerprint")
			}
			for _, flags := range []agent.SignatureFlags{1, 6, 8, 255} {
				if _, err := Sign(signer, payload, flags); !errors.Is(err, ErrSignatureFlags) {
					t.Fatalf("flags %d: %v", flags, err)
				}
			}
			if public.Type() == ssh.KeyAlgoRSA {
				if _, err := Sign(signer, payload, 0); !errors.Is(err, ErrSignatureFlags) {
					t.Fatalf("RSA SHA-1: %v", err)
				}
			}
		})
	}
}

func TestSSHImportPassphraseAndRejectedInputs(t *testing.T) {
	t.Parallel()
	_, raw, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	passphrase := []byte("distinctive-import-passphrase")
	encrypted, err := ssh.MarshalPrivateKeyWithPassphrase(raw, "discarded-comment", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	input := pem.EncodeToMemory(encrypted)
	for _, wrong := range [][]byte{nil, []byte("wrong-passphrase")} {
		if _, _, err := Import(input, wrong); !errors.Is(err, ErrPassphrase) {
			t.Fatalf("wrong passphrase: %v", err)
		}
	}
	material, metadata, err := Import(input, passphrase)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ssh.ParsePrivateKey(material); err != nil {
		t.Fatalf("canonical key still encrypted: %v", err)
	}
	if bytes.Contains(material, passphrase) || strings.Contains(metadata.PublicKey, "discarded-comment") {
		t.Fatal("retained import-only data")
	}
	for _, input := range [][]byte{
		[]byte("not-a-key-secret-sentinel"),
		append([]byte("leading junk\n"), material...),
		bytes.Repeat([]byte("x"), MaxPrivateKeyBytes+1),
		append(bytes.Clone(material), material...),
		pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("bad")}),
		append(bytes.Clone(material), []byte("extra secret trailing data")...),
	} {
		if _, _, err := Import(input, nil); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("invalid import: %v", err)
		}
	}
	for _, text := range []string{metadata.PublicKey + "\n" + metadata.PublicKey, "command=\"ls\" " + metadata.PublicKey} {
		if _, err := PublicKey(text); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("invalid public identity: %v", err)
		}
	}
	public, err := ssh.NewPublicKey(raw.Public())
	if err != nil {
		t.Fatal(err)
	}
	certificate := &ssh.Certificate{Key: public, CertType: ssh.UserCert}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := certificate.SignCert(rand.Reader, signer); err != nil {
		t.Fatal(err)
	}
	if _, err := PublicKey(string(ssh.MarshalAuthorizedKey(certificate))); !errors.Is(err, ErrUnsupportedKey) {
		t.Fatalf("certificate: %v", err)
	}
	malformed := ed25519.PrivateKey(bytes.Clone(raw))
	malformed[len(malformed)-1] ^= 1
	badBlock, err := ssh.MarshalPrivateKey(malformed, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Import(pem.EncodeToMemory(badBlock), nil); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Ed25519 public half does not match seed: %v", err)
	}
}
