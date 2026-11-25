package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
)

// opencodeSeedCommand is the mounted pure-Go guest initializer. It never starts
// a shared service. It has OpenCode create or migrate its store, validates the store,
// then seeds and configures. Credential input is the trusted
// node's bounded OpenCodeSeedFor payload containing registered sentinels; the
// host mint establishes that boundary.
func opencodeSeedCommand() *cobra.Command {
	var configOnly, versionOnly bool
	command := noJSONCommand(&cobra.Command{
		Use: "opencode-seed", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if versionOnly {
				executable, err := exec.LookPath("opencode")
				if err != nil {
					return fmt.Errorf("resolve guest OpenCode executable: %w", err)
				}
				return opencodeserver.RequireSupported(cmd.Context(), executable, os.Environ(), nil)
			}
			var request vm.OpenCodeGuestRequest
			if !configOnly {
				var err error
				request, err = vm.DecodeOpenCodeGuestRequest(cmd.InOrStdin())
				if err != nil {
					return fmt.Errorf("decode OpenCode guest request: %w", err)
				}
			}
			location, err := opencodeserver.Locate(cmd.Context(), os.Environ(), nil)
			// Caller validation: --config-dir reports a guest without opencode on
			// its PATH as empty output, so the node skips the OpenCode package
			// install for an image that ships no OpenCode. An opencode that is
			// present but unsupported still fails.
			if configOnly && errors.Is(err, exec.ErrNotFound) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("resolve OpenCode guest store: %w", err)
			}
			if configOnly {
				_, err := fmt.Fprint(cmd.OutOrStdout(), location.ConfigDir)
				if err != nil {
					return fmt.Errorf("write OpenCode guest configuration directory: %w", err)
				}
				return nil
			}
			// Initial preparation and every refresh run the same sequence: a
			// topic that gained OpenCode work after its first preparation has
			// no store yet, and an existing store keeps its rows.
			if err := location.CreateStore(cmd.Context()); err != nil {
				return fmt.Errorf("create OpenCode guest store: %w", err)
			}
			if err := vm.PrepareOpenCodeGuestStore(cmd.Context(), location.Database); err != nil {
				return fmt.Errorf("prepare OpenCode guest credential store: %w", err)
			}
			if err := vm.ApplyOpenCodeGuestRequest(cmd.Context(), location.Database, location.ConfigDir, request); err != nil {
				return fmt.Errorf("apply OpenCode guest request: %w", err)
			}
			return nil
		},
	})
	command.Flags().BoolVar(&configOnly, "config-dir", false, "Print the native configuration directory, or nothing when opencode is not on PATH")
	command.Flags().BoolVar(&versionOnly, "check-version", false, "Check the guest OpenCode version without opening its store")
	return command
}
