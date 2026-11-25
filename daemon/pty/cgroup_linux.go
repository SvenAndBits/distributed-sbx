package pty

import (
	"os/exec"
	"syscall"
)

func setCgroup(cmd *exec.Cmd, fd int) {
	// An absent delegated tree leaves the ordinary PTY spawn unchanged.
	if fd == 0 {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
}
