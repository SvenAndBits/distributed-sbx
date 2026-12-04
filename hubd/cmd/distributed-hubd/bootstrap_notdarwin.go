//go:build !darwin

package main

import (
	"io"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// bootstrapHubEncryption off darwin does nothing at setup time. The macOS build
// roots the DEK in the login Keychain from here; Linux roots it through systemd,
// which prepares the plaintext DEK the hub reads, and is wired in its own slice.
// Keeping the call site platform-neutral means the darwin bootstrap is the only
// place that reaches the Keychain.
func bootstrapHubEncryption(_ setup.Host, _ map[string]string, _ io.Writer) error {
	return nil
}
