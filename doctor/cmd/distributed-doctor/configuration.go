package main

import (
	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/spf13/cobra"
)

func newRestoreConfigurationCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "restore-hub-configuration <database> <environment-file> <revision> <file-hash>",
		Hidden: true,
		Args:   cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			return doctor.RestoreHubConfigurationFile(cmd.Context(), args[0], args[1], args[2], args[3])
		},
	}
}
