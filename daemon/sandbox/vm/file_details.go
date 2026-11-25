//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"strings"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// ResolvePath follows all guest symlinks, including directory components.
func (f *Files) ResolvePath(ctx context.Context, root, p string) (string, error) {
	at, _, err := f.resolve(ctx, root, p)
	if err != nil {
		return "", err
	}
	// Classify absent caller paths before readlink -f, which exits nonzero
	// for a missing parent without distinguishing it from execution failures.
	if _, err := f.stat(ctx, at, p); err != nil {
		return "", err
	}
	out, err := f.sb.Shell(ctx, "readlink -f -- "+shellQuote(at), microsandbox.WithExecTimeout(guestStatBudget))
	if err != nil {
		return "", fmt.Errorf("resolve guest file: %w", err)
	}
	if !out.Success() {
		return "", fmt.Errorf("resolve guest file exited %d: %s", out.ExitCode(), strings.TrimSpace(out.Stderr()))
	}
	return strings.TrimSuffix(out.Stdout(), "\n"), nil
}
