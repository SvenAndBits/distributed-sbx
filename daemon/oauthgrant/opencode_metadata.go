package oauthgrant

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
)

// nativeAccountID matches the native OpenAI plugin's access-token claim order.
// The provider authenticates the token; these claims are account metadata only.
// ID tokens are unnecessary here and must never be forwarded into the guest.
func nativeAccountID(access string) string {
	parts := strings.Split(access, ".")
	if len(parts) != 3 || len(access) > MaxSentinelBytes {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		AccountID string `json:"chatgpt_account_id"`
		Auth      struct {
			AccountID string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
		Organizations []struct {
			ID string `json:"id"`
		} `json:"organizations"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	if claims.AccountID != "" {
		return claims.AccountID
	}
	if claims.Auth.AccountID != "" {
		return claims.Auth.AccountID
	}
	if len(claims.Organizations) != 0 {
		return claims.Organizations[0].ID
	}
	return ""
}

// withNativeMetadata retains unrelated account fields and replaces only native
// facts present in this token response. A replacement login must not retain the
// old OpenAI account header when its new access token names a different account.
func withNativeMetadata(value opencodecredentials.Value, integration, access, refresh, scope string) (opencodecredentials.Value, error) {
	if integration != "openai" && (integration != "anthropic" || scope == "") {
		return value, nil // These responses carry no configured account metadata update.
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(value.Raw()), &fields); err != nil {
		return opencodecredentials.Value{}, opencodecredentials.ErrShape
	}
	metadata := map[string]json.RawMessage{}
	if raw, ok := fields["metadata"]; ok {
		if json.Unmarshal(raw, &metadata) != nil || metadata == nil {
			return opencodecredentials.Value{}, opencodecredentials.ErrShape
		}
	}
	if integration == "openai" {
		delete(metadata, "accountID")
		id := nativeAccountID(access)
		if id != "" && !holdsSecret(id, access, refresh) {
			metadata["accountID"], _ = json.Marshal(id)
		}
	}
	if integration == "anthropic" && scope != "" {
		metadata["scopes"], _ = json.Marshal(strings.Fields(scope))
	}
	fields["metadata"], _ = json.Marshal(metadata)
	raw, err := json.Marshal(fields)
	if err != nil {
		return opencodecredentials.Value{}, opencodecredentials.ErrShape
	}
	parsed, err := opencodecredentials.ParseValue(string(raw))
	if err != nil {
		return opencodecredentials.Value{}, fmt.Errorf("parse native OAuth metadata value: %w", err)
	}
	return parsed, nil
}
