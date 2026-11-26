//go:build !claude_native_refresh_proof

package claudecredentials

// operatorConsentedProof is false outside the separately built real-provider
// refresh proof: an ordinary test binary never selects the default Keychain,
// whatever its environment says.
func operatorConsentedProof() bool { return false }
