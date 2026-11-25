package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func cloneFile(src *os.File, dst string) (*os.File, error) {
	dir, err := os.Open(filepath.Dir(dst))
	if err != nil {
		return nil, fmt.Errorf("open clone directory: %w", err)
	}
	err = unix.Fclonefileat(int(src.Fd()), int(dir.Fd()), filepath.Base(dst), 0)
	err = errors.Join(err, dir.Close())
	if err != nil {
		return nil, fmt.Errorf("clone candidate: %w", err)
	}
	out, err := os.OpenFile(dst, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open clone candidate: %w", err)
	}
	return out, nil
}
