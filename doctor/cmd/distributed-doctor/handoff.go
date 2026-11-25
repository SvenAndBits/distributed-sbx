package main

import (
	"fmt"
	"os"
	"syscall"
)

// handOff replaces this process with the doctor that was just installed.
//
// exec rather than a child: the new doctor takes the terminal, the exit status
// and the signals, and what the operator sees is one command that finished
// the plan rather than two that each did half. Nothing comes back from a
// successful exec, so what this returns is only ever why it could not.
func handOff(args []string) error {
	if err := syscall.Exec(args[0], args, os.Environ()); err != nil {
		return fmt.Errorf("hand over to %s: %w", args[0], err)
	}

	return nil
}
