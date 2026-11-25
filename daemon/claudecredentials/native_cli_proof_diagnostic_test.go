//go:build claude_native_cli_proof

package claudecredentials

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Diagnostics select facts, never raw output or arbitrary JSON string values.
// This is not a credential schema validator: auth status remains the subject.
func proofToolDiagnostic(stdout, stderr []byte) string {
	parts := []string{fmt.Sprintf("stdout=%d bytes stderr=%d bytes", len(stdout), len(stderr))}
	var status struct {
		LoggedIn   *bool  `json:"loggedIn"`
		AuthMethod string `json:"authMethod"`
	}
	if json.Unmarshal(stdout, &status) == nil && status.LoggedIn != nil {
		parts = append(parts, fmt.Sprintf("auth status loggedIn=%t", *status.LoggedIn))
		switch status.AuthMethod {
		case "none", "claude.ai", "third_party", "api_key_helper", "oauth_token", "api_key":
			parts = append(parts, "authMethod="+status.AuthMethod)
		default:
			parts = append(parts, "authMethod=unrecognized (withheld)")
		}
	} else {
		parts = append(parts, "no auth-status JSON boolean")
	}
	// Only fixed error labels leave the process; command excerpts can contain
	// tokens even when a command itself has no secret argument.
	for _, phrase := range []string{"unknown option", "unknown command", "User interaction is not allowed", "The specified item could not be found", "SecKeychainSearchCopyNext", "SecKeychainItemCopyContent", "not logged in", "SyntaxError", "EACCES", "EPERM", "ENOENT"} {
		if strings.Contains(string(stderr), phrase) {
			parts = append(parts, "stderr category="+phrase)
		}
	}
	// Apple's errSecInteractionNotAllowed (-25308) has this fixed error text.
	// Do not derive a native OSStatus from the truncated POSIX exit code (36).
	if strings.Contains(string(stderr), "User interaction is not allowed.") {
		parts = append(parts, "native error=errSecInteractionNotAllowed (-25308)")
	}
	return strings.Join(parts, "; ")
}

func TestNativeClaudeProofDiagnostic(t *testing.T) {
	for _, input := range []string{
		`{"loggedIn":false,"authMethod":"none","accessToken":"secret-token"}`,
		`{"loggedIn":true,"authMethod":"secret-token","email":"secret-token"}`,
		`not JSON secret-token`,
	} {
		got := proofToolDiagnostic([]byte(input), []byte("unknown option secret-token EACCES"))
		if strings.Contains(got, "secret-token") || !strings.Contains(got, "stderr category=unknown option") || !strings.Contains(got, "stderr category=EACCES") {
			t.Fatalf("unsafe or missing command diagnostic: %s", got)
		}
	}
	got := proofToolDiagnostic([]byte(`{"loggedIn":false,"authMethod":"none"}`), nil)
	if !strings.Contains(got, "loggedIn=false; authMethod=none") {
		t.Fatalf("missing native auth-status failure facts: %s", got)
	}
	got = proofToolDiagnostic([]byte("secret-token"), []byte("security: SecKeychainSearchCopyNext: User interaction is not allowed. secret-token"))
	if strings.Contains(got, "secret-token") || !strings.Contains(got, "native error=errSecInteractionNotAllowed (-25308)") || !strings.Contains(got, "stderr category=SecKeychainSearchCopyNext") {
		t.Fatalf("unsafe or missing security read diagnostic: %s", got)
	}
}
