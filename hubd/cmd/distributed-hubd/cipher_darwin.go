//go:build darwin

package main

import (
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/hubcrypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
)

// resolveCipher on macOS prefers an explicit plaintext DEK file if one was
// configured — an operator pointing --dek-file at a key they manage keeps that
// contract — and otherwise unwraps the DEK in the data directory, using
// the KEK in the operator's login Keychain. This is the macOS runtime path from
// the design: the hub itself unwraps at boot, so no plaintext DEK is ever
// written to disk the way systemd writes one on Linux.
//
// It reads a key and never makes one. Minting the DEK, wrapping it and showing
// the recovery code exactly once are `setup`'s job on every platform, and this
// path deliberately does not shortcut that on macOS because it could: a hub that
// bootstrapped itself here would behave differently from the Linux one, and
// would have to put the recovery code somewhere nobody is watching.
//
// A missing key on both paths is (nil, nil): the hub runs degraded, exactly as
// it does for an absent DEK file, until setup has bootstrapped encryption.
func resolveCipher(dekFile, dataDir string) (*crypt.Cipher, error) {
	if cipher, err := loadCipher(dekFile); err != nil || cipher != nil {
		return cipher, err
	}

	provider, err := keychainProvider()
	if err != nil {
		return nil, err
	}

	return hubcrypt.LoadWrappedDEK(provider, dataDir)
}
