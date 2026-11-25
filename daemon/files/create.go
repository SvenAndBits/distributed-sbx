package files

import (
	"fmt"
	"path/filepath"
	"strings"
)

// CreationRelative validates the creation destination before the guest file
// backend creates parents. Creation never names the root itself or traverses with .. .
func CreationRelative(root, path string) (string, error) {
	if !filepath.IsAbs(root) || !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q under %q: %w", path, root, ErrNotAbsolute)
	}
	for _, part := range strings.Split(path, "/") {
		// The caller must name a destination, not a traversal to another one.
		if part == "." || part == ".." {
			return "", fmt.Errorf("create %q: traversal %w", path, ErrEscapes)
		}
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", fmt.Errorf("creation path: %w", err)
	}
	if rel == "." || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("create %q under %q: %w", path, root, ErrEscapes)
	}
	return rel, nil
}
