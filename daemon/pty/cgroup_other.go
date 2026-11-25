//go:build !linux

package pty

import "os/exec"

func setCgroup(_ *exec.Cmd, _ int) {}
