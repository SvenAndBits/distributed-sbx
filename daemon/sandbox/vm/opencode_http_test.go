package vm

import (
	"encoding/json"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestOpenCodeGuestHTTPPreservesOtherProviderModelAndVariantSettings(t *testing.T) {
	var config map[string]any
	if err := json.Unmarshal([]byte(`{"providers":{"openai":{"settings":{"transport":"websocket","baseURL":"https://custom.example","timeout":123},"models":{"custom":{"settings":{"transport":"websocket","reasoningEffort":"high"},"variants":[{"id":"custom","settings":{"transport":"websocket","temperature":0.5}}]}}},"unrelated":{"settings":{"transport":"websocket"},"models":{"custom":{"settings":{"transport":"websocket"}}}}},"model":{"providerID":"openai","model":"custom"}}`), &config); err != nil {
		t.Fatal(err)
	}
	grants := []sandbox.OAuthGrant{{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "openai"}}}, {OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "xai"}}}}
	if err := OpenCodeGuestHTTPConfig(config, grants); err != nil {
		t.Fatal(err)
	}
	providers := config["providers"].(map[string]any)
	openai := providers["openai"].(map[string]any)
	settings := openai["settings"].(map[string]any)
	if settings["transport"] != "http" || settings["baseURL"] != "https://custom.example" || settings["timeout"] != float64(123) {
		t.Fatalf("provider settings = %v", settings)
	}
	model := openai["models"].(map[string]any)["custom"].(map[string]any)
	settings = model["settings"].(map[string]any)
	if settings["transport"] != "http" || settings["reasoningEffort"] != "high" {
		t.Fatalf("model settings = %v", settings)
	}
	variant := model["variants"].([]any)[0].(map[string]any)
	settings = variant["settings"].(map[string]any)
	if settings["transport"] != "http" || settings["temperature"] != 0.5 || variant["id"] != "custom" {
		t.Fatalf("variant changed unrelated settings: %v", variant)
	}
	if providers["xai"].(map[string]any)["settings"].(map[string]any)["transport"] != "http" {
		t.Fatal("xai still defaults to WebSocket")
	}
	unrelated := providers["unrelated"].(map[string]any)
	if unrelated["settings"].(map[string]any)["transport"] != "websocket" || unrelated["models"].(map[string]any)["custom"].(map[string]any)["settings"].(map[string]any)["transport"] != "websocket" {
		t.Fatal("unrelated provider changed")
	}
}
