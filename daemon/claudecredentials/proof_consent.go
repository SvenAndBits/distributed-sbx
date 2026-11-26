//go:build !claude_native_refresh_proof

package claudecredentials

// operatorConsentedProof is true only in the separately built real-provider
// refresh proof, which an operator runs by hand with explicit consent.
const operatorConsentedProof = false
