package sshkeys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// MaxPrivateKeyBytes bounds import parsing before expensive passphrase work.
const MaxPrivateKeyBytes = 64 << 10

var (
	ErrInvalidKey     = errors.New("invalid or unsupported OpenSSH key; use Ed25519, RSA, or ECDSA")
	ErrPassphrase     = errors.New("OpenSSH key requires the correct passphrase")
	ErrUnsupportedKey = errors.New("unsupported SSH key type; use Ed25519, RSA, or ECDSA")
	ErrSignatureFlags = errors.New("unsupported SSH signature flags; RSA requires SHA-256 or SHA-512")
)

// Import parses exactly one OpenSSH private key and returns canonical unencrypted
// material for immediate hub sealing. It never retains the passphrase or comment.
// Neither the returned bytes nor a signer belong in a public JSON response.
func Import(privateKey, passphrase []byte) ([]byte, Key, error) {
	// The caller supplies untrusted pasted key material, not arbitrary PEM bundles.
	if len(privateKey) > MaxPrivateKeyBytes {
		return nil, Key{}, ErrInvalidKey
	}
	privateKey = bytes.TrimSpace(privateKey)
	if !bytes.HasPrefix(privateKey, []byte("-----BEGIN OPENSSH PRIVATE KEY-----")) {
		return nil, Key{}, ErrInvalidKey
	}
	block, rest := pem.Decode(privateKey)
	if block == nil || block.Type != "OPENSSH PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 || len(block.Headers) != 0 {
		return nil, Key{}, ErrInvalidKey
	}
	raw, err := ssh.ParseRawPrivateKey(pem.EncodeToMemory(block))
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if len(passphrase) == 0 {
			return nil, Key{}, ErrPassphrase
		}
		raw, err = ssh.ParseRawPrivateKeyWithPassphrase(pem.EncodeToMemory(block), passphrase)
		if err != nil {
			return nil, Key{}, ErrPassphrase
		}
	}
	// Parser errors can contain input-derived text; keep secret-bearing errors fixed.
	if err != nil {
		return nil, Key{}, ErrInvalidKey
	}
	// The import parser checks Ed25519's length, but not that its cached public
	// half matches the seed. Reject a malformed caller key before storing it.
	if key, ok := raw.(*ed25519.PrivateKey); ok {
		if !bytes.Equal(ed25519.NewKeyFromSeed(key.Seed()), *key) {
			return nil, Key{}, ErrInvalidKey
		}
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil || !supported(signer.PublicKey()) {
		return nil, Key{}, ErrUnsupportedKey
	}
	canonical, err := ssh.MarshalPrivateKey(raw, "")
	if err != nil {
		return nil, Key{}, ErrInvalidKey
	}
	public := signer.PublicKey()
	return pem.EncodeToMemory(canonical), Key{
		Algorithm: public.Type(), Fingerprint: ssh.FingerprintSHA256(public),
		PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(public))),
	}, nil
}

func supported(key ssh.PublicKey) bool {
	switch key.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoRSA, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
		return true
	default:
		return false
	}
}

// PublicKey parses a single public identity, ignoring its comment but rejecting
// authorized_keys options and certificates. Useful for GitHub registration checks.
func PublicKey(text string) (ssh.PublicKey, error) {
	text = strings.TrimSpace(text)
	// ParseAuthorizedKey skips malformed lines; a single identity must not do so.
	if strings.ContainsAny(text, "\r\n\x00") {
		return nil, ErrInvalidKey
	}
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(text))
	// The caller may submit multiple lines or authorization options accidentally.
	if err != nil || len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, ErrInvalidKey
	}
	if !supported(key) {
		return nil, ErrUnsupportedKey
	}
	return key, nil
}

// Sign signs agent payload bytes without weakening the requested algorithm.
// RSA's zero flags mean SHA-1 in the agent protocol and are deliberately refused.
func Sign(signer ssh.Signer, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	// The caller's flags must select exactly one algorithm supported by this key.
	if !supported(signer.PublicKey()) {
		return nil, ErrUnsupportedKey
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoRSA {
		if flags != 0 {
			return nil, ErrSignatureFlags
		}
		signature, err := signer.Sign(rand.Reader, data)
		if err != nil {
			return nil, fmt.Errorf("sign SSH payload: %w", err)
		}
		return signature, nil
	}
	var algorithm string
	switch flags {
	case agent.SignatureFlagRsaSha256:
		algorithm = ssh.KeyAlgoRSASHA256
	case agent.SignatureFlagRsaSha512:
		algorithm = ssh.KeyAlgoRSASHA512
	default:
		return nil, ErrSignatureFlags
	}
	algorithmSigner, ok := signer.(ssh.AlgorithmSigner)
	if !ok {
		return nil, fmt.Errorf("RSA signer cannot select SHA-2: %w", ErrSignatureFlags)
	}
	signature, err := algorithmSigner.SignWithAlgorithm(rand.Reader, data, algorithm)
	if err != nil {
		return nil, fmt.Errorf("sign SSH payload with SHA-2: %w", err)
	}
	return signature, nil
}
