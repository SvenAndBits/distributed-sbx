package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
)

// newWaitSystemCommand is the sudo child of fix and update that waits for a
// system daemon they just started to answer: its socket and its configuration
// are root's, and the operator's doctor can read neither.
func newWaitSystemCommand(m doctor.Machine) *cobra.Command {
	return &cobra.Command{
		Use:    "wait-system <node|hubd>",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := doctor.WaitSystem(cmd.Context(), m, doctor.Component(args[0])); err != nil {
				return fmt.Errorf("wait for the system %s: %w", args[0], err)
			}

			return nil
		},
	}
}
