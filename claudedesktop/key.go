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

// ensureKey generates the helper's Ed25519 key when it has none.
func ensureKey(paths Paths) error {
	_, err := os.Stat(paths.Key())
	if err == nil {
		_, err = publicKey(paths)
		return err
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
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + keyComment + "\n"
	if err := writeAtomic(paths.Key()+".pub", []byte(line), 0o600); err != nil {
		return err
	}
	return writeAtomic(paths.Key(), pem.EncodeToMemory(block), 0o600)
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
