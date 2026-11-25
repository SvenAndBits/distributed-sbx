//go:build unix

package vaultexec

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

type terminalControl struct {
	file       *os.File
	fd         int
	group      int
	childGroup int
}

func commandTerminal() (*terminalControl, error) {
	// /dev/tty names this process's controlling terminal, independently of any
	// stdin/stdout redirection. This descriptor is ours, never the child's stdin.
	file, err := os.OpenFile("/dev/tty", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		// A service or detached caller legitimately has no controlling terminal.
		if errors.Is(err, syscall.ENXIO) {
			return nil, nil
		}
		return nil, fmt.Errorf("open controlling terminal: %w", err)
	}
	terminal := &terminalControl{file: file, fd: int(file.Fd()), group: syscall.Getpgrp()}
	if _, err := terminal.isForeground(); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return terminal, nil
}

func (t *terminalControl) isForeground() (bool, error) {
	group, err := unix.IoctlGetInt(t.fd, unix.TIOCGPGRP)
	if err != nil {
		return false, fmt.Errorf("read terminal foreground group: %w", err)
	}
	return group == t.group, nil
}

func (t *terminalControl) setForeground(group int) error {
	// Defends terminal ownership changes made by the background wrapper. The
	// kernel requires SIGTTOU ignored or blocked, not merely caught.
	ignored := signal.Ignored(syscall.SIGTTOU)
	if !ignored {
		signal.Ignore(syscall.SIGTTOU)
		defer signal.Reset(syscall.SIGTTOU)
	}
	if err := unix.IoctlSetPointerInt(t.fd, unix.TIOCSPGRP, group); err != nil {
		return fmt.Errorf("set terminal foreground group: %w", err)
	}
	return nil
}

func (t *terminalControl) restore() error {
	// Defends the shell's terminal when the wrapper was resumed with bg: only
	// reclaim it if our child group still owns it, never from an unrelated job.
	group, err := unix.IoctlGetInt(t.fd, unix.TIOCGPGRP)
	if err != nil {
		return fmt.Errorf("read terminal owner before restoration: %w", err)
	}
	if group == t.group {
		return nil
	}
	// A child's foreground group is recorded by resume/initial handoff.
	if group != t.childGroup {
		return nil
	}
	return t.setForeground(t.group)
}

func (t *terminalControl) resume(child int) error {
	foreground, err := t.isForeground()
	if err != nil {
		return err
	}
	// fg gives the terminal to the wrapper; bg leaves it with the shell. A
	// background child reading stdin then stops with SIGTTIN, like a normal job.
	if foreground {
		return t.setForeground(child)
	}
	return nil
}
