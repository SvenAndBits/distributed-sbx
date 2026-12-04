//go:build claude_native_refresh_proof && (!darwin || !cgo)

package oauthgrant

import (
	"errors"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
)

const providerNativeAvailable = false

// Only makes the complete driver compile-checkable off macOS; this cannot
// satisfy the proof. Execution fails rather than simulating native authority.
func readProviderMetadata(claudecredentials.Profile) (providerMetadata, error) {
	return providerMetadata{}, errors.New("native metadata proof requires macOS and cgo")
}
