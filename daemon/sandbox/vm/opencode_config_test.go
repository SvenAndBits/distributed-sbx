package vm

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodetest"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestOpenCodeGuestNativePluginDeclarationsSurviveGrantRefresh(t *testing.T) {
	for _, auth := range []string{
		`"@ex-machina/opencode-anthropic-auth@2.0.0-next.5"`,
		`{"package":"@ex-machina/opencode-anthropic-auth@2.0.0-next.5","options":{"retained":true}}`,
	} {
		t.Run(auth, func(t *testing.T) {
			home := t.TempDir()
			config := filepath.Join(home, "config")
			work := filepath.Join(home, "work")
			database := filepath.Join(home, "native.db")
			for _, dir := range []string{config, work} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			distributed := filepath.Join(config, OpenCodeGuestPackageDirectory)
			encodedPath, err := json.Marshal(distributed)
			if err != nil {
				t.Fatal(err)
			}
			body := `{"model":"openai/chosen","plugins":[` + string(encodedPath) + `,"@private/plugin","-opencode.tool.shell",` + auth + `,{"package":"./local-plugin","options":{"retained":true}}],"providers":{"openai":{"settings":{"transport":"websocket","temperature":0.3}},"other":{"settings":{"transport":"websocket"}}}}`
			global, project := filepath.Join(config, "opencode.json"), filepath.Join(work, "opencode.json")
			for _, file := range []string{global, project} {
				if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{"HOME=" + home, "OPENCODE_CONFIG_DIR=" + config, "OPENCODE_CONFIG_CONTENT=" + body}
			opencodetest.Store(t, database)
			seed := validGuestSeed()
			openAI := seed
			openAI.CredentialID = "cred_0123456789abABCDEFGHIJKLMO"
			openAI.Integration, openAI.Method = "openai", "chatgpt-headless"
			openAI.Metadata = map[string]any{}
			grants := []sandbox.OAuthGrant{
				{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "anthropic"}}},
				{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "openai"}}},
			}
			var expected map[string]any
			if err := json.Unmarshal([]byte(body), &expected); err != nil {
				t.Fatal(err)
			}
			original := expected["plugins"].([]any)
			var candidate any = OpenCodeGuestAuthPlugin
			if strings.HasPrefix(auth, "{") {
				candidate = map[string]any{"package": OpenCodeGuestAuthPlugin, "options": map[string]any{"retained": true}}
			}
			expected["providers"].(map[string]any)["openai"].(map[string]any)["settings"].(map[string]any)["transport"] = "http"
			// The global document declares the paired package last; inline
			// content is loaded after it and keeps its entries in place.
			globalPlugins := []any{original[1], original[2], original[4], candidate, map[string]any{"package": distributed}}
			inlinePlugins := []any{original[0], original[1], original[2], original[4], candidate}
			assertDocument := func(body []byte, plugins []any) {
				t.Helper()
				var actual map[string]any
				if err := json.Unmarshal(body, &actual); err != nil {
					t.Fatal(err)
				}
				expected["plugins"] = plugins
				if !reflect.DeepEqual(actual, expected) {
					t.Fatalf("native configuration changed unexpectedly:\ngot %#v\nwant %#v", actual, expected)
				}
			}
			for _, access := range []string{seed.Access, "DISTRIBUTED_OAUTH_access_" + strings.Repeat("b", 64)} {
				seed.Access = access
				if err := ApplyOpenCodeGuestRequest(t.Context(), database, config, OpenCodeGuestRequest{Configure: true, Seeds: []OpenCodeSeed{seed, openAI}}); err != nil {
					t.Fatal(err)
				}
				written, err := os.ReadFile(global)
				if err != nil {
					t.Fatal(err)
				}
				assertDocument(written, globalPlugins)
				if unchanged, err := os.ReadFile(project); err != nil || string(unchanged) != body {
					t.Fatalf("the project document changed: %q %v", unchanged, err)
				}
				configured, err := OpenCodeGuestEnvironment(env, grants)
				if err != nil {
					t.Fatal(err)
				}
				assertDocument([]byte(strings.TrimPrefix(configured[2], "OPENCODE_CONFIG_CONTENT=")), inlinePlugins)
				env = configured
				routing, err := os.ReadFile(filepath.Join(distributed, "oauth-routing.json"))
				if err != nil {
					t.Fatal(err)
				}
				var route map[string]string
				if err := json.Unmarshal(routing, &route); err != nil {
					t.Fatal(err)
				}
				if route["anthropicGrant"] != access {
					t.Fatal("grant refresh did not update Anthropic routing")
				}
			}
		})
	}
}

// OpenCode V2 reads the V1 "plugin" list beside "plugins"; an Anthropic
// authentication plugin declared in either is the one the grant pins.
func TestOpenCodeGuestPluginOrderFoldsTheV1PluginList(t *testing.T) {
	config := t.TempDir()
	global := filepath.Join(config, "opencode.json")
	if err := os.WriteFile(global, []byte(`{"plugin":["v1-plugin",["@ex-machina/opencode-anthropic-auth@1.0.0",{"kept":true}],["tuple-plugin",{"a":1}]],"plugins":["v2-plugin"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	grants := []sandbox.OAuthGrant{{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "anthropic"}}}}
	if err := configureOpenCodeGuestConfig(config, grants, true, false); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(global)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	want := []any{
		"v1-plugin",
		map[string]any{"package": "tuple-plugin", "options": map[string]any{"a": float64(1)}},
		"v2-plugin",
		map[string]any{"package": OpenCodeGuestAuthPlugin, "options": map[string]any{"kept": true}},
		map[string]any{"package": filepath.Join(config, OpenCodeGuestPackageDirectory)},
	}
	if _, kept := document["plugin"]; kept || !reflect.DeepEqual(document["plugins"], want) {
		t.Fatalf("plugins = %s", body)
	}
}

// A guest with no global document gets one; an existing opencode.jsonc is
// rewritten in place rather than shadowed by a new opencode.json.
func TestOpenCodeGuestConfigCreatesOnlyAMissingGlobalDocument(t *testing.T) {
	grants := []sandbox.OAuthGrant{{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "openai"}}}}
	empty := t.TempDir()
	if err := configureOpenCodeGuestConfig(empty, grants, false, false); err != nil {
		t.Fatal(err)
	}
	created, err := os.ReadFile(filepath.Join(empty, "opencode.json"))
	if err != nil || !bytes.Contains(created, []byte(`"transport": "http"`)) {
		t.Fatalf("created global document = %q %v", created, err)
	}
	jsonc := t.TempDir()
	if err := os.WriteFile(filepath.Join(jsonc, "opencode.jsonc"), []byte("{ // comment\n\"model\":\"openai/chosen\",}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := configureOpenCodeGuestConfig(jsonc, grants, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(jsonc, "opencode.json")); !os.IsNotExist(err) {
		t.Fatalf("opencode.json created beside opencode.jsonc: %v", err)
	}
	rewritten, err := os.ReadFile(filepath.Join(jsonc, "opencode.jsonc"))
	if err != nil || !bytes.Contains(rewritten, []byte(`"transport": "http"`)) || !bytes.Contains(rewritten, []byte(`"model": "openai/chosen"`)) {
		t.Fatalf("rewritten opencode.jsonc = %q %v", rewritten, err)
	}
}

// The hub MCP server and its permission are merged into the guest's global
// document beside the login's own keys, and removed again when MCP is off.
func TestOpenCodeGuestConfigRegistersAndRemovesTheHubMCPServer(t *testing.T) {
	config := t.TempDir()
	global := filepath.Join(config, "opencode.json")
	if err := os.WriteFile(global, []byte(`{"model":"anthropic/kept","mcp":{"servers":{"other":{"type":"local","command":["other"]}}},"permissions":[{"action":"bash","resource":"*","effect":"ask"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]any {
		t.Helper()
		body, err := os.ReadFile(global)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(body, &document); err != nil {
			t.Fatal(err)
		}
		return document
	}
	other := map[string]any{"type": "local", "command": []any{"other"}}
	ask := map[string]any{"action": "bash", "resource": "*", "effect": "ask"}
	allow := map[string]any{"action": "distributed-hub_*", "resource": "*", "effect": "allow"}
	hub := map[string]any{"type": "local", "command": []any{LayerMCP}, "timeout": map[string]any{"execution": float64(openCodeHubMCPTimeout.Milliseconds())}, "codemode": false}
	// Twice: a refresh must not add a second permission entry.
	for range 2 {
		if err := configureOpenCodeGuestConfig(config, nil, false, true); err != nil {
			t.Fatal(err)
		}
	}
	document := read()
	if document["model"] != "anthropic/kept" {
		t.Fatalf("unrelated key lost: %v", document)
	}
	if want := (map[string]any{"servers": map[string]any{"other": other, "distributed-hub": hub}}); !reflect.DeepEqual(document["mcp"], want) {
		t.Fatalf("mcp = %v, want %v", document["mcp"], want)
	}
	if want := []any{ask, allow}; !reflect.DeepEqual(document["permissions"], want) {
		t.Fatalf("permissions = %v, want %v", document["permissions"], want)
	}

	if err := configureOpenCodeGuestConfig(config, nil, false, false); err != nil {
		t.Fatal(err)
	}
	document = read()
	if document["model"] != "anthropic/kept" {
		t.Fatalf("unrelated key lost: %v", document)
	}
	if want := (map[string]any{"servers": map[string]any{"other": other}}); !reflect.DeepEqual(document["mcp"], want) {
		t.Fatalf("mcp after disable = %v, want %v", document["mcp"], want)
	}
	if want := []any{ask}; !reflect.DeepEqual(document["permissions"], want) {
		t.Fatalf("permissions after disable = %v, want %v", document["permissions"], want)
	}
}
