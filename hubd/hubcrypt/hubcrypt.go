// Package hubcrypt is the hub's encryption-at-rest bootstrap, one step above the
// crypto in hubd/store/crypt. It lives under hubd/ rather than in the shared
// setup package on purpose: it depends on crypt, and setup is imported by the
// node too — a setup that dragged in the hub's crypt would put hub code in the
// node's image.
package hubcrypt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
)

// The hub's encryption-at-rest bootstrap, one step above the crypto. It is the
// orchestration the design calls for — generate a DEK, wrap it to the platform
// root, wrap it a second time to a recovery passphrase, and lay both wraps down
// in the hub's data directory — written against the crypt.KeyProvider seam rather than
// against any one platform. On macOS the provider is a login Keychain key; a
// test drives the same steps through crypt.SoftwareProvider, so the ordering,
// the file layout and the refusal-to-clobber are all exercised on Linux while
// the Keychain itself is exercised only on a Mac.
//
// The two on-disk wraps sit in the hub's data directory under fixed names. Both are
// safe to keep in the clear: the platform wrap is useless without the platform
// root, and the recovery blob is useless without the passphrase.

const (
	// wrappedDEKName is the DEK sealed to the platform root — the login Keychain
	// on macOS. It is the file the hub opens at every boot.
	wrappedDEKName = "hub-dek.wrapped"
	// recoveryBlobName is the DEK sealed a second time to the recovery
	// passphrase, the bridge back when the platform root is gone.
	recoveryBlobName = "hub-dek.recovery.json"
)

// ErrAlreadyBootstrapped reports a directory that already holds a platform wrap.
// Bootstrapping again would mint a fresh DEK and orphan every secret sealed under
// the old one, so it refuses rather than overwrite.
var ErrAlreadyBootstrapped = errors.New("setup: this hub's encryption is already bootstrapped")

// WrappedDEKPath is where the platform-wrapped DEK sits for a database in dir.
func WrappedDEKPath(dir string) string {
	return filepath.Join(dir, wrappedDEKName)
}

// RecoveryBlobPath is where the recovery keyslot blob sits for a database in dir.
func RecoveryBlobPath(dir string) string {
	return filepath.Join(dir, recoveryBlobName)
}

// BootstrapHubEncryption performs the one-time encryption bootstrap for a hub
// whose database lives in dir, sealing the DEK both to the platform root behind
// provider and to a freshly generated recovery passphrase. It returns that
// passphrase for the caller to show the operator exactly once; the DEK itself is
// never returned and never written in the clear.
//
// It refuses a directory that is already bootstrapped, because a second DEK would
// strand every secret sealed under the first.
func BootstrapHubEncryption(provider crypt.KeyProvider, dir string) (string, error) {
	wrappedPath := WrappedDEKPath(dir)
	if _, err := os.Stat(wrappedPath); err == nil {
		return "", ErrAlreadyBootstrapped
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("check for an existing platform wrap: %w", err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("make room for the encryption keys: %w", err)
	}

	dek, err := crypt.NewDEK()
	if err != nil {
		return "", fmt.Errorf("generate the data encryption key: %w", err)
	}

	// The platform wrap: sealed to the login Keychain (or whatever roots the
	// provider), written first so a failure here leaves nothing half-done.
	wrapped, err := provider.Wrap(dek)
	if err != nil {
		return "", fmt.Errorf("wrap the DEK to the platform root: %w", err)
	}
	if err := os.WriteFile(wrappedPath, wrapped, 0o600); err != nil {
		return "", fmt.Errorf("write the platform-wrapped DEK: %w", err)
	}

	// The recovery wrap: an independent second keyslot from a passphrase the
	// operator keeps. If this half fails, the platform wrap already written is
	// removed so the directory is not left in a bootstrapped-but-unrecoverable
	// state that ErrAlreadyBootstrapped would then refuse to repair.
	passphrase, err := crypt.GenerateRecoveryPassphrase()
	if err != nil {
		_ = os.Remove(wrappedPath)

		return "", fmt.Errorf("generate the recovery passphrase: %w", err)
	}

	blob, err := crypt.WrapRecovery(dek, passphrase)
	if err != nil {
		_ = os.Remove(wrappedPath)

		return "", fmt.Errorf("wrap the DEK to the recovery passphrase: %w", err)
	}
	encoded, err := blob.Marshal()
	if err != nil {
		_ = os.Remove(wrappedPath)

		return "", fmt.Errorf("render the recovery blob: %w", err)
	}
	if err := os.WriteFile(RecoveryBlobPath(dir), encoded, 0o600); err != nil {
		_ = os.Remove(wrappedPath)

		return "", fmt.Errorf("write the recovery blob: %w", err)
	}

	return passphrase, nil
}

// LoadWrappedDEK opens the platform-wrapped DEK for a database in dir and builds
// the column cipher from it, unwrapping through provider. This is the hub's
// macOS runtime path: no plaintext DEK is ever written to disk, the wrapped file
// is opened at boot and the DEK is unwrapped straight into memory through the
// login Keychain. A directory with no wrap yet is (nil, nil) — the hub runs
// degraded, exactly as it does for an absent DEK file on Linux.
func LoadWrappedDEK(provider crypt.KeyProvider, dir string) (*crypt.Cipher, error) {
	wrapped, err := os.ReadFile(WrappedDEKPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil //nolint:nilnil // no wrap yet is a real, non-error state: run degraded
	}
	if err != nil {
		return nil, fmt.Errorf("read the platform-wrapped DEK: %w", err)
	}

	dek, err := provider.Unwrap(wrapped)
	if err != nil {
		return nil, fmt.Errorf("unwrap the DEK through the platform root: %w", err)
	}

	cipher, err := crypt.NewCipher(dek)
	if err != nil {
		return nil, fmt.Errorf("build the column cipher: %w", err)
	}

	return cipher, nil
}

// RecoverWrappedDEK re-roots a hub to the machine it is running on. It opens the
// DEK through the recovery keyslot with the operator's passphrase and writes a
// fresh platform wrap under provider, replacing whatever was there.
//
// This is the other half of the keyslot pattern the design describes: two
// independent wraps of one DEK, so either can be lost without losing the
// secrets. The platform wrap opens it at every boot; this opens it when the
// platform root is gone — a Keychain item deleted, a new user account — and
// writes a platform wrap for wherever the hub now is.
//
// It doubles as portability. Carry the database and the recovery blob to
// another machine, run this, and the hub is rooted there. The old wrap does not
// travel and does not need to — it was bound to a machine that stayed behind,
// and this overwrites it — so the passphrase is the bridge across the gap.
//
// A wrong passphrase is crypt.ErrRecovery and nothing is written — the existing
// wrap stays exactly as it was, so a mistyped code costs nothing. It returns the
// path it wrote, because a caller may need to point something at it.
func RecoverWrappedDEK(provider crypt.KeyProvider, dir, passphrase string) (string, error) {
	raw, err := os.ReadFile(RecoveryBlobPath(dir))
	if err != nil {
		return "", fmt.Errorf("read the recovery keyslot: %w", err)
	}

	blob, err := crypt.ParseRecoveryBlob(raw)
	if err != nil {
		return "", fmt.Errorf("parse the recovery keyslot: %w", err)
	}

	dek, err := crypt.UnwrapRecovery(blob, passphrase)
	if err != nil {
		return "", fmt.Errorf("open the recovery keyslot: %w", err)
	}

	// Wrapping comes before writing, so a provider that refuses — a Keychain that
	// will not answer — leaves the old wrap in place rather than truncating it.
	wrapped, err := provider.Wrap(dek)
	if err != nil {
		return "", fmt.Errorf("wrap the DEK to this machine: %w", err)
	}

	path := WrappedDEKPath(dir)
	if err := os.WriteFile(path, wrapped, 0o600); err != nil {
		return "", fmt.Errorf("write the re-wrapped DEK %s: %w", path, err)
	}

	return path, nil
}
