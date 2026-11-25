//go:build sandboxvm

package vm

import (
	"context"
	"fmt"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// ImageDigest is the manifest digest of the image the runtime holds under
// ref. Project-image preparation verifies it before publishing a claim or
// booting; post-boot reporting records the bytes actually used, whether pulled
// or built here.
func (m *Manager) ImageDigest(ctx context.Context, ref string) (string, error) {
	handle, err := microsandbox.Image.Get(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("asking the runtime about %s: %w", ref, err)
	}
	if handle.ManifestDigest() == "" {
		return "", fmt.Errorf("the runtime holds %s but reports no digest for it", ref)
	}
	return handle.ManifestDigest(), nil
}

// RemoveImage takes an image out of the runtime's cache. An image that is
// not there is already removed; one a sandbox still uses stays, and says so
// — the caller decides whether that is fine (a rebuild retags over it) or
// whether it must go (a deleted topic, which removes with force).
func (m *Manager) RemoveImage(ctx context.Context, ref string, force bool) error {
	err := m.runtime.RemoveImage(ctx, ref, force)
	if err == nil || microsandbox.IsKind(err, microsandbox.ErrImageNotFound) {
		return nil
	}
	return fmt.Errorf("removing %s from the runtime's cache: %w", ref, err)
}
