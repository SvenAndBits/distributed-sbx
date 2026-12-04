package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// `recover` re-roots this hub to the machine it is running on. The platform root
// is a single point of failure — a dead board, a rebuilt machine — and the
// recovery code is the second, independent way into the DEK. This verb takes the
// code, opens the DEK through the recovery keyslot, and re-roots it to whatever
// this machine has — the TPM on Linux, the login Keychain on macOS — so the hub
// boots here again.
//
// It doubles as migration: move the database and the data directory's recovery
// blob to a new machine, run this, and the hub is rooted in that machine's TPM or Keychain.

// newRecoverCommand re-roots the hub's key to this machine from the recovery
// code. It takes the machine so the resolution can be exercised without one.
func newRecoverCommand(
	host setup.Host, stdout, stderr io.Writer, stdin io.Reader,
) *cobra.Command {
	var (
		asked   hubPaths
		service string
	)

	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Re-root this hub's encryption key to this machine from the recovery code",
		Long: "Opens the hub's data encryption key with the recovery code and re-roots\n" +
			"it to what this machine has — the TPM on Linux, the login Keychain on\n" +
			"macOS — so a hub whose original machine is gone boots here again. This is\n" +
			"also how a hub migrates: move the database and the data directory with its\n" +
			"recovery blob to the new machine and run this.\n\n" +
			"The recovery code is read from the terminal or from stdin, never from an\n" +
			"argument: everything on a machine can read another process's argv.",

		// Like the password, the recovery code is never an argument — argv is
		// readable by everything on the machine, and this code opens every hub
		// secret. An operator who typed it after the word is told, not ignored.
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unexpected arguments: %v "+
					"(the recovery code is read from the terminal, and the database is named with --db)",
					args)
			}

			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runRecover(cmd.Context(), asked, setup.Scope(service), host, stdout, stderr, stdin)
		},
	}

	f := cmd.Flags()
	// No default on db, for the reason databaseFor spells out: `sudo` does not
	// read the daemon's environment file, so a built-in default would name the
	// wrong home and recover a hub that is not the one the operator meant.
	f.StringVar(&asked.db, "db", "", "the database whose hub to re-root")
	f.StringVar(&asked.dataDir, "data-dir", "",
		"the data directory holding the hub's key files; the database's directory unless set")
	f.StringVar(&service, "service", "", "which installed daemon to recover: system or user")

	return cmd
}

// runRecover resolves which hub is meant, reads the recovery code, and re-roots.
func runRecover(
	ctx context.Context, asked hubPaths, service setup.Scope, host setup.Host,
	stdout, stderr io.Writer, stdin io.Reader,
) error {
	paths, err := databaseFor(ctx, asked, service, host, stdout)
	if err != nil {
		return err
	}

	code, err := setup.AskSecret(stdin, stderr, "this hub's recovery code: ")
	if err != nil {
		return fmt.Errorf("ask for the recovery code: %w", err)
	}
	if code == "" {
		return errNoRecoveryCode
	}

	wrapped, err := recoverHubDEK(ctx, host.SealerOrDefault(), paths.dataDir, code, stdout)
	if errors.Is(err, crypt.ErrRecovery) {
		// The one failure an operator will actually hit: a mistyped or wrong code.
		// Said plainly, and nothing was changed — the old seal is still in place.
		return errors.New(
			"that recovery code does not open this hub's keyslot. Nothing was changed",
		)
	}
	if err != nil {
		return fmt.Errorf("recover the hub's key: %w", err)
	}

	// A hub carried to a new machine has the base unit but no drop-in yet, so
	// systemd would never unseal the key we just wrote. Point the unit at it and
	// reload, the same as setup does, so the hub boots here. On the same machine
	// this heals an existing drop-in rather than changing it.
	if err := pointUnitAtKey(ctx, host, service, wrapped, stdout); err != nil {
		return err
	}

	return write(stdout, "start the hub: it will unseal its secrets here now.\n")
}

// pointUnitAtKey writes the LoadCredentialEncrypted drop-in for the hub's unit
// and reloads systemd, so a freshly re-sealed key is loaded at boot. A no-op
// where there is no systemd: on macOS the hub unwraps its own key through the
// Keychain at boot, so there is no unit to point at anything.
func pointUnitAtKey(
	ctx context.Context, host setup.Host, service setup.Scope, wrapped string, stdout io.Writer,
) error {
	if !host.Systemd() {
		return nil
	}

	chosen, err := host.Choose(ctx, setup.Hub, service)
	if err != nil {
		return fmt.Errorf("decide which unit to point at the key: %w", err)
	}
	if err := setup.Explain(chosen, setup.Hub, stdout); err != nil {
		return fmt.Errorf("say which unit this is: %w", err)
	}

	if _, err := host.WriteCredentialDropin(chosen.Scope, wrapped); err != nil {
		return fmt.Errorf("point the unit at the re-sealed key: %w", err)
	}
	if err := host.DaemonReload(ctx, chosen.Scope); err != nil {
		return fmt.Errorf("reload the unit: %w", err)
	}

	return nil
}

// errNoRecoveryCode is an empty code: a pipe that sent nothing, or an operator
// who pressed enter. Rounded off to neither a retry nor a success.
var errNoRecoveryCode = errors.New("no recovery code given, so nothing was changed")
