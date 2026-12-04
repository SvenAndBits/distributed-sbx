//go:build linux || darwin

package fleetagent

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
)

// Publish writes an immutable public generation. The caller returns its path
// only after every file is complete. Retain generations until topic retirement:
// an OpenSSH process can still be reading an earlier configuration path.
func Publish(root, agents string, targets []fleet.Target) (directory string, result error) {
	if err := ProtectDirectory(root); err != nil {
		return "", err
	}
	directory, err := os.MkdirTemp(root, "config-")
	if err != nil {
		return "", transportError(err)
	}
	defer func() {
		if result != nil {
			result = errors.Join(result, os.RemoveAll(directory))
		}
	}()
	files, err := fleet.Files(directory, agents, targets)
	if err != nil {
		return "", transportError(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o600); err != nil {
			return "", transportError(err)
		}
	}
	return directory, nil
}
