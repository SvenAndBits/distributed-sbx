package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
)

// newBackupCommand is the narrow sudo child of update and fix. It neither
// discovers a machine nor installs or restarts anything, and does not enter
// the user-manager checks. Its output is captured by the unprivileged parent.
// The label is what the backup comes before: a release, or a schema.
func newBackupCommand(stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:    "backup-hub-database <database> <label>",
		Hidden: true,
		Args:   cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			note, err := doctor.BackupHubDatabase(cmd.Context(), args[0], args[1])
			if err != nil {
				return fmt.Errorf("back up the hub's database: %w", err)
			}
			if _, err := fmt.Fprintln(stdout, note); err != nil {
				return fmt.Errorf("write the backup result: %w", err)
			}
			return nil
		},
	}
}
