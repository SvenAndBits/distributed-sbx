//go:build !darwin || !cgo

package claudecredentials

import "encoding/json"

type Keychain struct{}

// NewKeychain selects a store; unsupported builds remain unsupported.
func NewKeychain(path string) Keychain { return Keychain{} }

func Available() bool { return false }

func (Keychain) ReadNative(profile Profile) (Item, error) {
	return Item{}, &Error{Kind: UnsupportedBuild}
}

func (Keychain) UpdateOAuth(item Item, changes map[string]json.RawMessage) error {
	return &Error{Kind: UnsupportedBuild}
}

func (Keychain) InitializeNative(profile Profile, payload []byte) error {
	return &Error{Kind: UnsupportedBuild}
}
