//go:build !linux

package storage

import (
	"context"
	"os"
)

// sparseCopy has no portable extent query, so it reads the whole source and
// writes only its nonzero blocks: the copy costs the disk's whole capacity.
func sparseCopy(ctx context.Context, out, in *os.File) error {
	return zeroScanCopy(ctx, out, in, 0)
}
