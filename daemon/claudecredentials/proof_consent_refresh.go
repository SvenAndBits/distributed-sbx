//go:build claude_native_refresh_proof

package claudecredentials

// operatorConsentedProof lets the real-provider refresh proof
// (make claude-native-refresh-proof) select the operator's default Keychain.
// The proof refuses to run without DISTRIBUTED_CLAUDE_PROVIDER_PROOF consent.
const operatorConsentedProof = true
