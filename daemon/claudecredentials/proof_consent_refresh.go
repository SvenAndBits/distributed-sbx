//go:build claude_native_refresh_proof

package claudecredentials

import "os"

// ProviderProofConsent is the value of DISTRIBUTED_CLAUDE_PROVIDER_PROOF with
// which the operator authorizes the real-provider refresh proof
// (make claude-native-refresh-proof). The proof in daemon/oauthgrant requires
// the same value, so the two cannot drift.
const ProviderProofConsent = "I_AUTHORIZE_EXISTING_CI_ACCOUNT_TOKEN_ROTATION_AND_TWO_MODEL_REQUESTS"

// operatorConsentedProof lets the real-provider refresh proof select the
// operator's default Keychain, and only while the operator's consent is in the
// environment. A build with this tag that runs synthetic fixture tests
// (make claude-keychain-test) has no consent and keeps the guard.
func operatorConsentedProof() bool {
	return os.Getenv("DISTRIBUTED_CLAUDE_PROVIDER_PROOF") == ProviderProofConsent
}
