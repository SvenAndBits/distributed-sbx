//go:build darwin && cgo

package claudecredentials

import "errors"

// InitializeNative is only for explicitly requested foreground initialization.
// The node/doctor action establishes desktop availability and interactive consent.
// Use {} for empty storage, not a fabricated login. Ordinary reads never call it.
// Add without -U rejects a concurrent creator. Tool completion is definitive but
// does not prove atomic retained ownership or access from another security session.
func (k Keychain) InitializeNative(profile Profile, payload []byte) error {
	return k.initializeNative(profile, payload, "")
}

// Only the opt-in synthetic proof supplies a cleanup-provenance marker.
func (k Keychain) initializeNative(profile Profile, payload []byte, ownership string) error {
	if _, err := object(payload); err != nil {
		return err
	}
	if _, err := nativeIdentity(k.path, profile); err == nil {
		return &Error{Kind: Conflict}
	} else {
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != Missing {
			return err
		}
	}
	arguments := []string{"add-generic-password", "-w", string(payload)}
	if ownership != "" {
		arguments = append(arguments, "-G", ownership)
	}
	_, err := runSecurity(k.path, profile, arguments...)
	return securityInitializationError(err)
}
