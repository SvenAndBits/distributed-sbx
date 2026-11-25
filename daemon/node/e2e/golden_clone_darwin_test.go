//go:build sandboxvm

package e2e_test

import (
	"os"

	"golang.org/x/sys/unix"
)

func goldenNativeClone(src, dst *os.File) error {
	if err := os.Remove(dst.Name()); err != nil {
		return err
	}
	return unix.Fclonefileat(int(src.Fd()), unix.AT_FDCWD, dst.Name(), 0)
}
