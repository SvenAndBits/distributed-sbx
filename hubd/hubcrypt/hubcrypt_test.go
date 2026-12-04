package hubcrypt_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/hubcrypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
)

// softwareProvider is the real crypt.SoftwareProvider under a fixed KEK: it
// exercises the exact wrap/unwrap path the login Keychain will, without the
// Keychain. The bootstrap orchestration cannot tell it apart from the macOS
// provider, which is the whole point of the seam.
func softwareProvider(t *testing.T) crypt.KeyProvider {
	t.Helper()

	kek := make([]byte, crypt.DEKSize)
	for i := range kek {
		kek[i] = byte(i)
	}
	p, err := crypt.NewSoftwareProvider(kek)
	if err != nil {
		t.Fatalf("build software provider: %v", err)
	}

	return p
}

// failingProvider fails on Wrap, standing in for a Keychain that refused —
// the machine has none, the Keychain is locked. It proves the bootstrap leaves
// nothing half-written when the platform root is unreachable.
type failingProvider struct{}

func (failingProvider) Wrap([]byte) ([]byte, error) {
	return nil, errors.New("keychain unavailable")
}

func (failingProvider) Unwrap([]byte) ([]byte, error) {
	return nil, errors.New("keychain unavailable")
}

func TestBootstrapHubEncryptionSealsBothKeyslots(t *testing.T) {
	dir := t.TempDir()
	provider := softwareProvider(t)

	passphrase, err := hubcrypt.BootstrapHubEncryption(provider, dir)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if passphrase == "" {
		t.Fatal("bootstrap returned an empty recovery passphrase")
	}

	// The platform wrap opens through the provider.
	wrapped, err := os.ReadFile(hubcrypt.WrappedDEKPath(dir))
	if err != nil {
		t.Fatalf("read wrapped DEK: %v", err)
	}
	fromPlatform, err := provider.Unwrap(wrapped)
	if err != nil {
		t.Fatalf("unwrap platform DEK: %v", err)
	}

	// The recovery wrap opens through the passphrase, and yields the *same* DEK.
	raw, err := os.ReadFile(hubcrypt.RecoveryBlobPath(dir))
	if err != nil {
		t.Fatalf("read recovery blob: %v", err)
	}
	blob, err := crypt.ParseRecoveryBlob(raw)
	if err != nil {
		t.Fatalf("parse recovery blob: %v", err)
	}
	fromRecovery, err := crypt.UnwrapRecovery(blob, passphrase)
	if err != nil {
		t.Fatalf("unwrap recovery DEK: %v", err)
	}

	if !bytes.Equal(fromPlatform, fromRecovery) {
		t.Fatal("the platform keyslot and the recovery keyslot open different DEKs")
	}

	// Neither wrap holds the DEK in the clear.
	if bytes.Contains(wrapped, fromPlatform) {
		t.Fatal("the platform-wrapped file contains the plaintext DEK")
	}
	if bytes.Contains(raw, fromRecovery) {
		t.Fatal("the recovery blob contains the plaintext DEK")
	}
}

func TestLoadWrappedDEKBuildsAWorkingCipher(t *testing.T) {
	dir := t.TempDir()
	provider := softwareProvider(t)

	if _, err := hubcrypt.BootstrapHubEncryption(provider, dir); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	cipher, err := hubcrypt.LoadWrappedDEK(provider, dir)
	if err != nil {
		t.Fatalf("load wrapped DEK: %v", err)
	}
	if cipher == nil {
		t.Fatal("load wrapped DEK returned no cipher after a bootstrap")
	}

	sealed, err := cipher.Encrypt([]byte("a hub secret"))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	opened, err := cipher.Decrypt(sealed)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if string(opened) != "a hub secret" {
		t.Fatalf("round trip = %q, want %q", opened, "a hub secret")
	}
}

func TestLoadWrappedDEKAbsentIsDegradedNotError(t *testing.T) {
	cipher, err := hubcrypt.LoadWrappedDEK(softwareProvider(t), t.TempDir())
	if err != nil {
		t.Fatalf("load with no wrap: %v", err)
	}
	if cipher != nil {
		t.Fatal("load with no wrap returned a cipher")
	}
}

func TestBootstrapRefusesToClobber(t *testing.T) {
	dir := t.TempDir()
	provider := softwareProvider(t)

	if _, err := hubcrypt.BootstrapHubEncryption(provider, dir); err != nil {
		t.Fatalf("first bootstrap: %v", err)
	}
	before, err := os.ReadFile(hubcrypt.WrappedDEKPath(dir))
	if err != nil {
		t.Fatalf("read wrap: %v", err)
	}

	_, err = hubcrypt.BootstrapHubEncryption(provider, dir)
	if !errors.Is(err, hubcrypt.ErrAlreadyBootstrapped) {
		t.Fatalf("second bootstrap error = %v, want ErrAlreadyBootstrapped", err)
	}

	after, err := os.ReadFile(hubcrypt.WrappedDEKPath(dir))
	if err != nil {
		t.Fatalf("re-read wrap: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("a refused bootstrap rewrote the existing platform wrap")
	}
}

func TestBootstrapRollsBackThePlatformWrapWhenTheRecoverySlotCannotBeWritten(t *testing.T) {
	dir := t.TempDir()
	provider := softwareProvider(t)

	// Occupy the recovery blob's path with a directory, so the platform Wrap
	// succeeds and is written, then the recovery blob's WriteFile fails — the
	// post-Wrap rollback branch that the failing-provider test cannot reach.
	if err := os.Mkdir(hubcrypt.RecoveryBlobPath(dir), 0o700); err != nil {
		t.Fatalf("occupy recovery path: %v", err)
	}

	_, err := hubcrypt.BootstrapHubEncryption(provider, dir)
	if err == nil {
		t.Fatal("bootstrap succeeded despite an unwritable recovery blob")
	}

	// The platform wrap that was written before the failure must be gone, so a
	// retry is not refused by ErrAlreadyBootstrapped over a DEK nothing can open.
	if _, err := os.Stat(hubcrypt.WrappedDEKPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the platform wrap was not rolled back: stat = %v", err)
	}
}

func TestBootstrapLeavesNothingWhenTheRootIsUnreachable(t *testing.T) {
	dir := t.TempDir()

	_, err := hubcrypt.BootstrapHubEncryption(failingProvider{}, dir)
	if err == nil {
		t.Fatal("bootstrap succeeded with a failing provider")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if e.Name() == filepath.Base(hubcrypt.WrappedDEKPath(dir)) ||
			e.Name() == filepath.Base(hubcrypt.RecoveryBlobPath(dir)) {
			t.Fatalf("a failed bootstrap left %s behind", e.Name())
		}
	}
}

// secondProvider is a provider under a different KEK: the machine the hub has
// been carried to, or the same machine after its Keychain item was lost. It
// cannot open what the first one sealed, which is the situation recovery exists
// for.
func secondProvider(t *testing.T) crypt.KeyProvider {
	t.Helper()

	kek := make([]byte, crypt.DEKSize)
	for i := range kek {
		kek[i] = byte(255 - i)
	}
	p, err := crypt.NewSoftwareProvider(kek)
	if err != nil {
		t.Fatalf("build the second software provider: %v", err)
	}

	return p
}

// TestRecoverReRootsToAnotherProvider is the whole point of the second keyslot:
// a hub whose platform root is gone, opened with the passphrase and re-wrapped
// to the root it has now. It is written as the migration it also serves —
// bootstrap under one provider, recover under another — because that is the
// case where the old wrap genuinely cannot be read.
func TestRecoverReRootsToAnotherProvider(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first := softwareProvider(t)

	passphrase, err := hubcrypt.BootstrapHubEncryption(first, dir)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	// The precondition, asserted rather than assumed: the new root cannot open
	// the old wrap. Without this the test would pass even if recovery did nothing.
	second := secondProvider(t)
	if _, err := hubcrypt.LoadWrappedDEK(second, dir); err == nil {
		t.Fatal("the second provider opened the first provider's wrap; the test proves nothing")
	}

	// What the DEK was, seen through the only thing that can see it: a value
	// sealed before recovery must still open after it.
	before, err := hubcrypt.LoadWrappedDEK(first, dir)
	if err != nil {
		t.Fatalf("open the wrap the bootstrap wrote: %v", err)
	}
	sealed, err := before.Encrypt([]byte("the operator's GitHub token"))
	if err != nil {
		t.Fatalf("seal a secret under the original DEK: %v", err)
	}

	wrapped, err := hubcrypt.RecoverWrappedDEK(second, dir, passphrase)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if wrapped != hubcrypt.WrappedDEKPath(dir) {
		t.Fatalf("recover wrote %s, want %s", wrapped, hubcrypt.WrappedDEKPath(dir))
	}

	after, err := hubcrypt.LoadWrappedDEK(second, dir)
	if err != nil {
		t.Fatalf("the new root cannot open the wrap recovery just wrote: %v", err)
	}

	opened, err := after.Decrypt(sealed)
	if err != nil {
		t.Fatalf("a secret sealed before recovery does not open after it: %v", err)
	}
	if string(opened) != "the operator's GitHub token" {
		t.Fatalf("got %q back, want the token that went in", opened)
	}
}

// TestRecoverRefusesAWrongPassphrase is the mistyped code, which is the failure
// an operator will actually meet. Nothing may change: the wrap that is there is
// the only way into the hub, and truncating it on a typo would end the hub.
func TestRecoverRefusesAWrongPassphrase(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	provider := softwareProvider(t)

	if _, err := hubcrypt.BootstrapHubEncryption(provider, dir); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	was, err := os.ReadFile(hubcrypt.WrappedDEKPath(dir))
	if err != nil {
		t.Fatalf("read the wrap the bootstrap wrote: %v", err)
	}

	if _, err := hubcrypt.RecoverWrappedDEK(provider, dir, "not-the-code"); !errors.Is(err, crypt.ErrRecovery) {
		t.Fatalf("recover with a wrong passphrase = %v, want crypt.ErrRecovery", err)
	}

	is, err := os.ReadFile(hubcrypt.WrappedDEKPath(dir))
	if err != nil {
		t.Fatalf("read the wrap after the refused recovery: %v", err)
	}
	if !bytes.Equal(was, is) {
		t.Fatal("a refused recovery rewrote the platform wrap")
	}
}

// TestRecoverWithoutAKeyslot is a hub that has no recovery blob beside it — a
// directory that was never bootstrapped, or one carried without that file. It
// must say so rather than write anything.
func TestRecoverWithoutAKeyslot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	if _, err := hubcrypt.RecoverWrappedDEK(softwareProvider(t), dir, "any-code"); err == nil {
		t.Fatal("recover succeeded with no recovery keyslot in the directory")
	}

	if _, err := os.Stat(hubcrypt.WrappedDEKPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed recovery left a platform wrap behind")
	}
}
