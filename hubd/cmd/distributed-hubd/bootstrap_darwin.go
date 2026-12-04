//go:build darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/hubcrypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// bootstrapEncryption on macOS does nothing. It is the systemd-and-TPM half of
// setup, and this machine has neither: the DEK is wrapped to the login Keychain
// by bootstrapHubEncryption below, and there is no unit to point at a sealed
// file. Kept so setup's call site stays platform-neutral.
func bootstrapEncryption(
	_ context.Context, _ setup.Host, _ setup.Scope, _ string, _ io.Writer,
) error {
	return nil
}

// keychainProvider is the one place this command reaches the macOS platform
// root, so bootstrapping, recovering and opening at boot cannot drift into
// naming different Keychain items.
func keychainProvider() (crypt.KeyProvider, error) {
	provider, err := crypt.OpenKeychainProvider("")
	if err != nil {
		return nil, fmt.Errorf("open the login Keychain: %w", err)
	}

	return provider, nil
}

// bootstrapHubEncryption is the macOS encryption bootstrap: it mints the DEK,
// wraps it to a key encryption key held in the operator's login Keychain,
// writes both that wrap and a recovery keyslot in the data directory, and shows
// the recovery passphrase once.
//
// It runs on every `setup` and is idempotent: a hub already bootstrapped is left
// exactly as it was, because re-minting the DEK would strand every secret sealed
// under the old one. The recovery code is shown only on the run that creates it —
// there is deliberately no way to redisplay it, matching the design.
func bootstrapHubEncryption(host setup.Host, configured map[string]string, stdout io.Writer) error {
	// Which platform this is, is the host's to say rather than the build's.
	// Everything else in setup — units, paths, scopes — is decided from Host, and
	// a host with systemd is one the TPM half of setup is installing for, whose
	// key is not this machine's to wrap. Without this, a build for macOS reaches
	// the operator's real Keychain whenever it is handed a host that is not this
	// machine: which is exactly what setup's own tests do, and they would have
	// written a live KEK under the daemon's own service name while running.
	//
	// It is the exact complement of the guard in bootstrapEncryption, which is
	// the same question asked from the other side.
	if host.Systemd() {
		return nil
	}

	dataDir := configuredDataDir(configured)
	if dataDir == "" {
		db, err := userDatabasePath(host)
		if err != nil {
			return fmt.Errorf("find where the hub keeps its database: %w", err)
		}
		dataDir = filepath.Dir(db)
	}

	provider, err := keychainProvider()
	if err != nil {
		return err
	}

	passphrase, err := hubcrypt.BootstrapHubEncryption(provider, dataDir)
	if errors.Is(err, hubcrypt.ErrAlreadyBootstrapped) {
		return nil
	}
	if err != nil {
		return err
	}

	return showKeychainRecoveryCode(stdout, passphrase)
}

// showKeychainRecoveryCode prints the recovery passphrase once, with the instruction to
// keep it. It is never written to a file and never shown again; the operator was
// told, and keeping it is theirs.
func showKeychainRecoveryCode(stdout io.Writer, passphrase string) error {
	return write(stdout,
		"\nEncryption at rest is on. This is the hub's recovery code, shown once:\n\n"+
			"    %s\n\n"+
			"Save it in a password manager now. It is the only way back to this hub's\n"+
			"secrets if the login Keychain is ever lost — a wiped machine, a new\n"+
			"account, a database carried to another Mac. It is not stored anywhere\n"+
			"and cannot be shown again.\n\n",
		passphrase)
}

// recoverHubDEK re-roots the hub to this Mac. It opens the DEK through the
// recovery keyslot with the operator's passphrase and writes a fresh wrap under
// a key encryption key in the login Keychain, minting that KEK if the machine
// has none — which is the case recovery exists for.
//
// It is the macOS counterpart of the TPM version in hubdek.go, which is built
// off darwin only. Both take the same recovery blob, because setup writes the
// same one on both platforms; only the wrap they produce differs.
//
// The sealer is the Linux TPM seam and is unused here. It stays in the signature
// so `recover` reads the same on both platforms rather than growing a
// build-tagged call site.
//
// A wrong passphrase is crypt.ErrRecovery and nothing is written: the existing
// wrap stays as it was, so a mistyped code costs nothing.
func recoverHubDEK(
	_ context.Context, _ setup.Sealer, dir, passphrase string, out io.Writer,
) (string, error) {
	provider, err := keychainProvider()
	if err != nil {
		return "", err
	}

	wrapped, err := hubcrypt.RecoverWrappedDEK(provider, dir, passphrase)
	if err != nil {
		return "", fmt.Errorf("re-root the hub's key to this machine: %w", err)
	}

	return wrapped, write(out,
		"the hub's key is wrapped to this machine's login Keychain (%s).\n", wrapped)
}
