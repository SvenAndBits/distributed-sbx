//go:build !darwin

package main

// The hub side of the Linux encryption bootstrap: generate the data encryption
// key, seal it to the machine's TPM2 through the setup package's systemd-creds
// seam, write the recovery keyslot, and recover through it.
//
// Built off darwin only. It used to compile everywhere, which is how
// `distributed-hubd recover` came to be a verb a Mac had and could not run: it
// probed for a TPM2 and refused, and past that it wrote a file the macOS
// runtime does not read. bootstrap_darwin.go carries the macOS half. The crypto lives
// here rather than in `setup` because `setup` is shared with the node daemon,
// which must not compile the hub's store in — so the DEK and the keyslot are the
// hub's, and only the seam and the unit drop-in are shared.

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The two files written in the hub's data directory. The wrapped DEK is what
// LoadCredentialEncrypted reads and the TPM unseals; the recovery blob is the
// second, passphrase-derived wrap that opens the DEK when the TPM is gone. Both
// are non-secret at rest — sealed and passphrase-wrapped respectively — and both
// are written 0600 anyway, because there is no reason for anything else to read
// them.
const (
	wrappedDEKFile = "hub-dek.cred"
	recoveryFile   = "hub-dek.recovery.json"
	dekFileMode    = 0o600
)

// errNoTPM2 is a Linux host with no usable TPM2. Setup fails on it rather than
// falling back to a key on disk: a key sealed to nothing is a key in the clear
// with extra steps, and the operator decided TPM-only. A host that is to run the
// hub has a TPM2, or it does not run the hub.
var errNoTPM2 = errors.New(
	"this machine has no usable TPM2, and the hub seals its secrets to one. " +
		"There is no host-key fallback: a Linux host that runs the hub has a TPM2",
)

// bootstrapHubDEK generates the DEK, seals it to the TPM2, writes the recovery
// keyslot, and shows the recovery code once. It returns the path of the
// wrapped-DEK file so the caller can point the unit at it.
//
// It is idempotent by the wrapped-DEK file: a hub whose DEK is already sealed
// here is left exactly as it is. Generating a fresh DEK over an existing one
// would orphan every secret already encrypted under the old key — the store
// would hold ciphertext no key on the machine can open — so a second setup must
// never do it. This is why the DEK is not regenerated on a re-run the way a
// password is: the password guards nothing but a login, and the DEK guards data.
func bootstrapHubDEK(ctx context.Context, sealer setup.Sealer, dir string, out io.Writer) (string, error) {
	wrappedPath := filepath.Join(dir, wrappedDEKFile)

	switch _, err := os.Stat(wrappedPath); {
	case err == nil:
		return wrappedPath, write(out,
			"hub encryption is already bootstrapped (%s); leaving the sealed key untouched.\n",
			wrappedPath)
	case !errors.Is(err, iofs.ErrNotExist):
		return "", fmt.Errorf("look for the sealed key at %s: %w", wrappedPath, err)
	}

	// TPM2 first, before a DEK is generated or a file is written, so a host that
	// cannot seal fails clean with nothing half-written.
	has, err := sealer.HasTPM2(ctx)
	if err != nil {
		return "", fmt.Errorf("check for a TPM2: %w", err)
	}
	if !has {
		return "", errNoTPM2
	}

	dek, err := crypt.NewDEK()
	if err != nil {
		return "", fmt.Errorf("generate the DEK: %w", err)
	}

	sealed, err := sealer.Seal(ctx, dek)
	if err != nil {
		return "", fmt.Errorf("seal the DEK: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("make room for the sealed key in %s: %w", dir, err)
	}

	passphrase, err := crypt.GenerateRecoveryPassphrase()
	if err != nil {
		return "", fmt.Errorf("generate the recovery passphrase: %w", err)
	}

	blob, err := crypt.WrapRecovery(dek, passphrase)
	if err != nil {
		return "", fmt.Errorf("wrap the DEK for recovery: %w", err)
	}
	marshalled, err := blob.Marshal()
	if err != nil {
		return "", fmt.Errorf("marshal the recovery keyslot: %w", err)
	}
	recoveryPath := filepath.Join(dir, recoveryFile)
	if err := os.WriteFile(recoveryPath, marshalled, dekFileMode); err != nil {
		return "", fmt.Errorf("write the recovery keyslot %s: %w", recoveryPath, err)
	}

	// The sealed key is written last, because it is what idempotence keys on: a
	// second setup that finds it leaves everything alone. Writing it before the
	// recovery blob would let a crash in the gap leave a hub with a sealed DEK and
	// no way back to it, and the re-run would skip on the file it did write.
	if err := os.WriteFile(wrappedPath, sealed, dekFileMode); err != nil {
		return "", fmt.Errorf("write the sealed key %s: %w", wrappedPath, err)
	}

	if err := showRecoveryCode(out, passphrase); err != nil {
		return "", err
	}

	return wrappedPath, nil
}

// showRecoveryCode prints the recovery passphrase once, with the instruction to
// save it. No confirm-back and no re-display: the operator was told, and keeping
// it is theirs. Losing it and the TPM together means re-entering the hub's
// secrets, which are all re-enterable — the design's deliberate trade.
func showRecoveryCode(out io.Writer, passphrase string) error {
	return write(out,
		"\n"+
			"  Hub secret encryption is on. This is the recovery code, shown once:\n"+
			"\n"+
			"      %s\n"+
			"\n"+
			"  Save it in a password manager now. It is the only way back to the hub's\n"+
			"  secrets if this machine's TPM is lost — `distributed-hubd recover` takes it.\n"+
			"  It is not shown again.\n"+
			"\n",
		passphrase)
}

// recoverHubDEK re-roots the hub to this machine. It opens the DEK through the
// recovery keyslot with the passphrase, re-seals it to the machine's own TPM2,
// and rewrites the sealed-DEK file the unit loads. Either wrap opens the DEK —
// the platform root at every boot, the passphrase when the platform root is gone
// — and this writes a fresh platform root for wherever the hub is now. It returns
// the path of the re-sealed file so the caller can point the unit at it, since a
// machine the database was carried to may have no drop-in yet.
//
// A wrong passphrase is crypt.ErrRecovery, reported cleanly and changing
// nothing. The re-seal fails on a host with no TPM2, before the sealed file is
// touched, so a failed recovery leaves the old seal in place.
func recoverHubDEK(
	ctx context.Context, sealer setup.Sealer, dir, passphrase string, out io.Writer,
) (string, error) {
	recoveryPath := filepath.Join(dir, recoveryFile)
	raw, err := os.ReadFile(recoveryPath)
	if err != nil {
		return "", fmt.Errorf("read the recovery keyslot %s: %w", recoveryPath, err)
	}
	blob, err := crypt.ParseRecoveryBlob(raw)
	if err != nil {
		return "", fmt.Errorf("parse the recovery keyslot: %w", err)
	}

	dek, err := crypt.UnwrapRecovery(blob, passphrase)
	if err != nil {
		return "", fmt.Errorf("open the recovery keyslot: %w", err)
	}

	has, err := sealer.HasTPM2(ctx)
	if err != nil {
		return "", fmt.Errorf("check for a TPM2: %w", err)
	}
	if !has {
		return "", errNoTPM2
	}

	sealed, err := sealer.Seal(ctx, dek)
	if err != nil {
		return "", fmt.Errorf("re-seal the DEK: %w", err)
	}

	wrappedPath := filepath.Join(dir, wrappedDEKFile)
	if err := os.WriteFile(wrappedPath, sealed, dekFileMode); err != nil {
		return "", fmt.Errorf("write the re-sealed key %s: %w", wrappedPath, err)
	}

	return wrappedPath, write(out,
		"the hub's key is re-sealed to this machine's TPM (%s).\n", wrappedPath)
}

// bootstrapEncryption seals the hub's data encryption key to this machine's TPM
// and points the unit at it. The macOS counterpart is bootstrapHubEncryption in
// bootstrap_darwin.go, which wraps the DEK to the login Keychain and has no unit
// to point anywhere. The sealed key and the recovery keyslot land in the
// hub's data directory.
//
// It runs only where systemd does, and only once a data directory is known:
// the configuration names one, or names a database whose directory it is. A
// hub with no DISTRIBUTED_DB is one the daemon will refuse to serve anyway, so
// this says the same thing here rather than sealing a key in a directory
// nobody named.
func bootstrapEncryption(
	ctx context.Context, host setup.Host, scope setup.Scope, dataDir string, stdout io.Writer,
) error {
	if !host.Systemd() {
		return nil
	}
	if dataDir == "" {
		return write(stdout, "no database configured, so encryption was not bootstrapped. "+
			"Run this again with --db, then the hub will seal its secrets to this machine's TPM.\n")
	}

	wrapped, err := bootstrapHubDEK(ctx, host.SealerOrDefault(), dataDir, stdout)
	if err != nil {
		return fmt.Errorf("bootstrap hub encryption: %w", err)
	}

	if _, err := host.WriteCredentialDropin(scope, wrapped); err != nil {
		return fmt.Errorf("point the unit at the sealed key: %w", err)
	}

	// The drop-in is new on disk; systemd re-reads its units so `enable --now`
	// below brings the hub up already carrying LoadCredentialEncrypted.
	if err := host.DaemonReload(ctx, scope); err != nil {
		return fmt.Errorf("reload the unit: %w", err)
	}

	return nil
}
