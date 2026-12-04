//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// writeTerraformFiles atomically replaces each file, resolving relative paths
// against the absolute repository root, and returns the written absolute paths
// in order. It refuses before writing anything when two files resolve to the
// same path. On error, the returned paths name only files already replaced;
// earlier writes are not undone.
func writeTerraformFiles(root string, files []vault.TerraformFile) ([]string, error) {
	paths := make([]string, len(files))
	owners := make(map[string]string, len(files))
	for i, file := range files {
		path := file.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		path = filepath.Clean(path)
		// Two outputs resolving to one file would let the later one silently
		// overwrite the earlier one's resources.
		if owner, ok := owners[path]; ok {
			return nil, fmt.Errorf("terraform.output %q and %q resolve to the same file %s", owner, file.Path, path)
		}
		owners[path] = file.Path
		paths[i] = path
	}
	var written []string
	for i, file := range files {
		if err := writeTerraform(paths[i], file.Content); err != nil {
			return written, fmt.Errorf("write Terraform %s: %w", paths[i], err)
		}
		written = append(written, paths[i])
	}
	return written, nil
}

func writeTerraform(path, content string) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".vault-*.tf.tmp")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	temporary := file.Name()
	replaced := false
	defer func() {
		// Disk failures leave the destination intact; remove only our temporary.
		if !replaced {
			err = errors.Join(err, os.Remove(temporary))
		}
	}()
	_, writeErr := file.WriteString(content)
	modeErr := file.Chmod(0o644)
	closeErr := file.Close()
	if err := errors.Join(writeErr, modeErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("replace destination: %w", err)
	}
	replaced = true
	return nil
}
