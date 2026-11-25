package storage

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func cloneFile(src *os.File, dst string) (*os.File, error) {
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create clone candidate: %w", err)
	}
	if err := unix.IoctlFileClone(int(out.Fd()), int(src.Fd())); err != nil {
		return out, fmt.Errorf("reflink clone candidate: %w", err)
	}
	return out, nil
}
