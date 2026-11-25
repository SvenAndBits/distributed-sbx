//go:build darwin && cgo

// The login Keychain path, exercised against a real Keychain.
//
// This is the half of the hub's encryption that no Linux machine can run: the
// build tag above is the same one `keychain_darwin.go` carries, so this file
// exists only where the thing it tests does. On CI, on the Linux runner and in
// the CGO_ENABLED=0 cross-compiles it is not built at all — which is not a
// skip. There is no runtime branch here that quietly does less; the test either
// compiles and runs in full, or is not part of the binary.
//
// It needs a Mac with an unlocked login Keychain, which is what a developer
// running `make test` has and what an SSH session does not. On a locked one it
// fails loudly rather than passing vacuously.
//
// Each test names a Keychain service of its own and removes it afterwards, so a
// run leaves the operator's Keychain as it found it. That cleanup is not
// tidiness: `go test` builds a fresh binary whenever this package changes, and
// a fresh binary is a different application to the ACL that trusts whichever
// one created the item — so an item left behind would meet the approval dialog
// this design reserves for upgrades, on the next run, in an unattended suite.
package crypt

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

// keychainService is a service name nothing else uses, per test. The hub's own
// item lives under DefaultKeychainService, and a test writing there would put a
// test's KEK where the product looks for the real one.
func keychainService(t *testing.T) string {
	t.Helper()

	service := "com.github.svenandbits.distributed-sbx.hubd.dek-kek.test." + t.Name()
	t.Cleanup(func() {
		provider, err := OpenKeychainProvider(service)
		if err != nil {
			t.Errorf("open the login Keychain to clean up %s: %v", service, err)

			return
		}
		if err := provider.deleteKEK(); err != nil {
			t.Errorf("clean up: %v", err)
		}
	})

	return service
}

// TestKeychainWrapUnwrap is the round trip the whole macOS design rests on: a
// DEK sealed under a KEK the login Keychain holds, and opened again by reading
// that KEK back. If this passes, a Mac hub can hold an encrypted GitHub token.
func TestKeychainWrapUnwrap(t *testing.T) {
	provider, err := OpenKeychainProvider(keychainService(t))
	if err != nil {
		t.Fatalf("open the login Keychain: %v", err)
	}

	dek := make([]byte, DEKSize)
	if _, err := rand.Read(dek); err != nil {
		t.Fatalf("draw a DEK: %v", err)
	}

	wrapped, err := provider.Wrap(dek)
	if err != nil {
		t.Fatalf("wrap the DEK under the Keychain's KEK: %v", err)
	}

	// The wrapped form is what sits on disk beside the database, so it had
	// better not be the key itself.
	if bytes.Contains(wrapped, dek) {
		t.Fatal("the wrapped DEK contains the DEK in the clear")
	}

	opened, err := provider.Unwrap(wrapped)
	if err != nil {
		t.Fatalf("unwrap the DEK: %v", err)
	}
	if !bytes.Equal(opened, dek) {
		t.Fatalf("got a different key back: %x, want %x", opened, dek)
	}
}

// TestKeychainReusesOneKEK is what stops an upgrade or a second setup from
// orphaning every secret already sealed. The KEK is minted once and found
// thereafter; a provider that drew a fresh one on each Wrap would leave the
// wrapped DEK on disk unopenable.
func TestKeychainReusesOneKEK(t *testing.T) {
	service := keychainService(t)

	first, err := OpenKeychainProvider(service)
	if err != nil {
		t.Fatalf("open the login Keychain: %v", err)
	}

	dek := make([]byte, DEKSize)
	if _, err := rand.Read(dek); err != nil {
		t.Fatalf("draw a DEK: %v", err)
	}

	wrapped, err := first.Wrap(dek)
	if err != nil {
		t.Fatalf("wrap the DEK: %v", err)
	}

	// A second provider over the same service is the next boot of the hub.
	second, err := OpenKeychainProvider(service)
	if err != nil {
		t.Fatalf("open the login Keychain again: %v", err)
	}

	opened, err := second.Unwrap(wrapped)
	if err != nil {
		t.Fatalf("a second provider could not unwrap what the first sealed: %v", err)
	}
	if !bytes.Equal(opened, dek) {
		t.Fatal("a second provider opened the wrap to a different key")
	}
}

// TestKeychainUnwrapWithoutKEK is the carried-database case: a wrapped DEK from
// another Mac, and a Keychain with nothing in it. It must say so rather than
// mint a fresh KEK, which would look like success and leave the wrap
// permanently unopenable.
func TestKeychainUnwrapWithoutKEK(t *testing.T) {
	sealed, err := OpenKeychainProvider(keychainService(t))
	if err != nil {
		t.Fatalf("open the login Keychain: %v", err)
	}

	dek := make([]byte, DEKSize)
	if _, err := rand.Read(dek); err != nil {
		t.Fatalf("draw a DEK: %v", err)
	}

	wrapped, err := sealed.Wrap(dek)
	if err != nil {
		t.Fatalf("wrap the DEK: %v", err)
	}

	// A service that was never written to stands in for the Keychain of a
	// machine the database was carried to.
	elsewhere, err := OpenKeychainProvider(keychainService(t) + ".absent")
	if err != nil {
		t.Fatalf("open the login Keychain: %v", err)
	}

	if _, err := elsewhere.Unwrap(wrapped); !errors.Is(err, ErrNoKeychainKEK) {
		t.Fatalf("unwrapping without a KEK gave %v, want ErrNoKeychainKEK", err)
	}
}

// TestKeychainRejectsTampering is the AEAD half. The wrapped DEK is not a
// secret and sits in a file anything can write to, so a hub that accepted an
// edited one would be a hub whose key an attacker chooses.
func TestKeychainRejectsTampering(t *testing.T) {
	provider, err := OpenKeychainProvider(keychainService(t))
	if err != nil {
		t.Fatalf("open the login Keychain: %v", err)
	}

	dek := make([]byte, DEKSize)
	if _, err := rand.Read(dek); err != nil {
		t.Fatalf("draw a DEK: %v", err)
	}

	wrapped, err := provider.Wrap(dek)
	if err != nil {
		t.Fatalf("wrap the DEK: %v", err)
	}

	tampered := bytes.Clone(wrapped)
	tampered[len(tampered)-1] ^= 0xff

	if _, err := provider.Unwrap(tampered); err == nil {
		t.Fatal("the provider opened a wrapped DEK whose last byte had been flipped")
	}
}
