package claudedesktop

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
)

// keyComment names the key in the guest's authorized_keys.
const keyComment = "distributed-claude-desktop"

// ensureKey generates the helper's Ed25519 key when it has none, and writes
// its public half again from the private key when only that is missing.
func ensureKey(paths Paths) error {
	data, err := os.ReadFile(paths.Key())
	if err == nil {
		return ensurePublicKey(paths, data)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", paths.Key(), err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generate the SSH key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(private, keyComment)
	if err != nil {
		return fmt.Errorf("encode the SSH key: %w", err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		return fmt.Errorf("encode the SSH key: %w", err)
	}
	if err := writePublicKey(paths, key); err != nil {
		return err
	}
	return writeAtomic(paths.Key(), pem.EncodeToMemory(block), 0o600)
}

// ensurePublicKey checks the public half of the private key private, and
// writes it from the private key when the file is missing.
func ensurePublicKey(paths Paths, private []byte) error {
	_, err := publicKey(paths)
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		return fmt.Errorf("read %s: %w", paths.Key(), err)
	}
	return writePublicKey(paths, signer.PublicKey())
}

// writePublicKey writes key as the helper's public key file.
func writePublicKey(paths Paths, key ssh.PublicKey) error {
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + keyComment + "\n"
	return writeAtomic(paths.Key()+".pub", []byte(line), 0o600)
}

// publicKey is the helper's public key as one "ssh-ed25519 AAAA…" line,
// without a comment, as hubd's sshd routes take it.
func publicKey(paths Paths) (string, error) {
	data, err := os.ReadFile(paths.Key() + ".pub")
	if err != nil {
		return "", fmt.Errorf("read the helper's SSH key: %w", err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(data)
	if err != nil {
		return "", fmt.Errorf("read %s.pub: %w", paths.Key(), err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), nil
}
