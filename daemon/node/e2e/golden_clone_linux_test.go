//go:build sandboxvm

package e2e_test

import (
	"os"

	"golang.org/x/sys/unix"
)

func goldenNativeClone(src, dst *os.File) error {
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd()))
}
