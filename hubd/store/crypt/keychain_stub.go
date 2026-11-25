//go:build !darwin || !cgo

package crypt

import "errors"

// DefaultKeychainService is defined on every platform so callers can name it
// without a build tag; only the darwin+cgo build actually reaches a Keychain
// under it.
const DefaultKeychainService = "com.github.svenandbits.distributed-sbx.hubd.dek-kek"

// ErrNoKeychain reports that this build has no macOS Keychain to root a KEK in.
// The Keychain is reached through cgo against the Security framework, so this
// stub covers both cases that lack it: any non-darwin build, and a darwin build
// compiled with CGO_ENABLED=0. It is loud on purpose: a hub that cannot reach
// the Keychain must fail rather than quietly root its key in nothing.
var ErrNoKeychain = errors.New("crypt: the login Keychain needs a macOS build compiled with cgo")

// KeychainProvider is the placeholder for the macOS provider on any build
// without a reachable Keychain. It exists so the type name resolves in
// cross-platform code; it can never be constructed here.
type KeychainProvider struct{}

// OpenKeychainProvider always fails off darwin. The real implementation lives
// in keychain_darwin.go behind a cgo build.
func OpenKeychainProvider(_ string) (*KeychainProvider, error) {
	return nil, ErrNoKeychain
}

// Wrap can never be reached — OpenKeychainProvider refuses first — and is here
// only to satisfy KeyProvider at compile time off darwin.
func (*KeychainProvider) Wrap([]byte) ([]byte, error) {
	return nil, ErrNoKeychain
}

// Unwrap is the counterpart to Wrap, unreachable for the same reason.
func (*KeychainProvider) Unwrap([]byte) ([]byte, error) {
	return nil, ErrNoKeychain
}
