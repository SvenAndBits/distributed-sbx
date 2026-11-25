package vm

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/daemon/opencodetest"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

func validGuestSeed() OpenCodeSeed {
	return OpenCodeSeed{CredentialID: "cred_0123456789abABCDEFGHIJKLMN", Integration: "anthropic", Method: "claude-max", Access: "DISTRIBUTED_OAUTH_access_" + strings.Repeat("a", 64), Refresh: "DISTRIBUTED_OAUTH_refresh_" + strings.Repeat("b", 64), Metadata: map[string]any{"scopes": []string{"user:inference"}}}
}

func TestOpenCodeGuestStoreValidationNeverCreatesOrModifiesTheStore(t *testing.T) {
	for _, damage := range []string{"missing", "corrupt", "unrelated"} {
		t.Run(damage, func(t *testing.T) {
			database := filepath.Join(t.TempDir(), "native.db")
			if err := PrepareOpenCodeGuestStore(t.Context(), database); err == nil || !strings.Contains(err.Error(), "does not exist") {
				t.Fatalf("accepted a store OpenCode has not created: %v", err)
			}
			opencodetest.Store(t, database)
			if err := SeedOpenCodeGuest(t.Context(), database, validGuestSeed()); err != nil {
				t.Fatal(err)
			}
			if err := PrepareOpenCodeGuestStore(t.Context(), database); err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "missing":
				if err := os.Remove(database); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(database, []byte("corrupt preserved data"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "unrelated":
				if err := os.Remove(database); err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("sqlite", database)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.ExecContext(t.Context(), "CREATE TABLE unrelated (value TEXT)")
				if err := errors.Join(err, db.Close()); err != nil {
					t.Fatal(err)
				}
			}
			before, readErr := os.ReadFile(database)
			if err := PrepareOpenCodeGuestStore(t.Context(), database); err == nil {
				t.Fatal("damaged store was accepted")
			}
			after, afterErr := os.ReadFile(database)
			if (readErr == nil) != (afterErr == nil) || !bytes.Equal(before, after) {
				t.Fatal("failed validation modified the preserved database")
			}
		})
	}
}

func TestOpenCodeGuestConfigAndWithdrawnRoutingPreserveNativeAccounts(t *testing.T) {
	home := t.TempDir()
	database := filepath.Join(home, "native.db")
	config := filepath.Join(home, "config")
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(config, "opencode.jsonc")
	if err := os.WriteFile(global, []byte(`{ // retained choices
 "model":"openai/chosen", "plugins":[{"package":"user-plugin"}],
 "providers":{"openai":{"settings":{"transport":"websocket","temperature":0.2},"models":{"chosen":{"settings":{"transport":"websocket"},"variants":[{"id":"fast","settings":{"transport":"websocket"}}]}}}},
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(work, "opencode.json")
	projectBody := []byte(`{ // the operator's repository
"providers":{"openai":{"settings":{"transport":"websocket"}}},"permission":{"edit":"ask"},}`)
	if err := os.WriteFile(project, projectBody, 0o600); err != nil {
		t.Fatal(err)
	}
	seed := validGuestSeed()
	openAI := seed
	openAI.CredentialID = "cred_0123456789abABCDEFGHIJKLMO"
	openAI.Integration = "openai"
	openAI.Method = "chatgpt-headless"
	openAI.Metadata = map[string]any{"accountID": "native-account"}
	opencodetest.Store(t, database)
	request := OpenCodeGuestRequest{Seeds: []OpenCodeSeed{seed, openAI}, Configure: true}
	if err := ApplyOpenCodeGuestRequest(t.Context(), database, config, request); err != nil {
		t.Fatal(err)
	}
	routing := filepath.Join(config, OpenCodeGuestPackageDirectory, "oauth-routing.json")
	assertHarnessAsset(t, routing, []byte("{\n  \"anthropicGrant\": \""+seed.Access+"\"\n}\n"))
	body, err := os.ReadFile(global)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	provider := document["providers"].(map[string]any)["openai"].(map[string]any)
	if provider["settings"].(map[string]any)["transport"] != "http" {
		t.Fatal("global document retained websocket")
	}
	plugins := document["plugins"].([]any)
	if len(plugins) != 3 || plugins[0].(map[string]any)["package"] != "user-plugin" || plugins[1].(map[string]any)["package"] != OpenCodeGuestAuthPlugin || plugins[2].(map[string]any)["package"] != filepath.Join(config, OpenCodeGuestPackageDirectory) {
		t.Fatalf("global plugins = %v", plugins)
	}
	if document["model"] != "openai/chosen" {
		t.Fatal("user model changed")
	}
	if _, err := os.Stat(filepath.Join(config, "opencode.json")); !os.IsNotExist(err) {
		t.Fatalf("a second global document was created beside opencode.jsonc: %v", err)
	}
	if err := ApplyOpenCodeGuestRequest(t.Context(), database, config, OpenCodeGuestRequest{Configure: true, Seeds: []OpenCodeSeed{openAI}}); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(project); err != nil || !bytes.Equal(body, projectBody) {
		t.Fatalf("the project document changed: %q %v", body, err)
	}
	if _, err := os.Lstat(routing); !os.IsNotExist(err) {
		t.Fatal("withdrawn routing retained")
	}
	store, err := opencodecredentials.Open(t.Context(), database, opencodecredentials.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck // read-only fixture
	for _, integration := range []string{"anthropic", "openai"} {
		if _, err := store.Active(t.Context(), integration); err != nil {
			t.Fatal("withdrawal removed native account", err)
		}
	}
}

func TestOpenCodeGuestRequestRejectsMalformedTokensAndFields(t *testing.T) {
	seed := validGuestSeed()
	for _, mutate := range []func(*OpenCodeSeed){
		func(s *OpenCodeSeed) { s.Access = "" }, func(s *OpenCodeSeed) { s.Refresh = strings.Repeat("x", oauthgrant.MaxSentinelBytes+1) },
		func(s *OpenCodeSeed) { s.CredentialID = "not-native" }, func(s *OpenCodeSeed) { s.Method = "unknown" },
		func(s *OpenCodeSeed) { s.Metadata = map[string]any{"access": "real-token"} }, func(s *OpenCodeSeed) { s.Metadata = map[string]any{"scopes": true} },
	} {
		bad := seed
		mutate(&bad)
		body, err := json.Marshal(OpenCodeGuestRequest{Seeds: []OpenCodeSeed{bad}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeOpenCodeGuestRequest(bytes.NewReader(body)); err == nil {
			t.Fatal("invalid native seed accepted")
		}
	}
	for _, body := range []string{`{"seeds":"wrong"}`, `{"bootstrap":"true"}`, `{"unknown":"real-secret"}`, strings.Repeat(" ", OpenCodeGuestRequestLimit+1), `{} {}`} {
		if _, err := DecodeOpenCodeGuestRequest(strings.NewReader(body)); err == nil {
			t.Fatal("invalid request accepted")
		}
	}
	body, err := json.Marshal(OpenCodeGuestRequest{Seeds: []OpenCodeSeed{seed}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeOpenCodeGuestRequest(bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
}

// Mint through the production registry and build through the production grant
// adapter. Host fixture values are never passed as helper fields or logged.
func registeredJWTGuestSeed(t *testing.T, integration, account string) (OpenCodeSeed, oauthgrant.Grant) {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload, err := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": account}})
	if err != nil {
		t.Fatal("encode host fixture claims failed")
	}
	host := oauthgrant.Grant{Access: header + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x41}, 64)), Refresh: "host-fixture-opaque-refresh-" + account}
	registry, err := oauthgrant.NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pair, err := registry.For("topic-fixture", integration, sandbox.TokenShapeJWT, host)
	if err != nil {
		t.Fatal("register JWT fixture sentinels failed")
	}
	held, err := registry.Held("topic-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(held, pair.Access) || !slices.Contains(held, pair.Refresh) {
		t.Fatal("fixture sentinel pair was not registered")
	}
	grant := sandbox.OAuthGrant{Service: integration, OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: integration}}, CredentialID: "cred_0123456789abABCDEFGHIJKLMN", MethodID: "chatgpt-headless", AccessSentinel: pair.Access, RefreshSentinel: pair.Refresh, ExpiresAt: uint64(time.Now().Add(time.Hour).UnixMilli()), HostFields: map[string]any{"accountID": account}}
	if integration == "xai" {
		grant.MethodID = "device"
		grant.HostFields = map[string]any{}
	}
	seed, err := OpenCodeSeedFor(grant)
	if err != nil {
		t.Fatal(err)
	}
	if seed.Access == host.Access || seed.Access == host.Refresh || seed.Refresh == host.Access || seed.Refresh == host.Refresh {
		t.Fatal("host fixture credential reached seed fields")
	}
	if strings.Count(seed.Access, ".") != 2 || !strings.HasPrefix(seed.Refresh, "DISTRIBUTED_OAUTH_refresh_") {
		t.Fatal("JWT access or opaque refresh fallback was not retained")
	}
	return seed, host
}

func TestOpenCodeGuestRegisteredJWTSeedReachesHelperAndNativeStore(t *testing.T) {
	for _, integration := range []string{"openai", "xai"} {
		t.Run(integration, func(t *testing.T) {
			seed, host := registeredJWTGuestSeed(t, integration, "fixture-account")
			body, err := json.Marshal(OpenCodeGuestRequest{Seeds: []OpenCodeSeed{seed}})
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(body, []byte(host.Access)) || bytes.Contains(body, []byte(host.Refresh)) {
				t.Fatal("host fixture credentials reached helper payload")
			}
			request, err := DecodeOpenCodeGuestRequest(bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			database := filepath.Join(t.TempDir(), "native.db")
			opencodetest.Store(t, database)
			if err := ApplyOpenCodeGuestRequest(t.Context(), database, "", request); err != nil {
				t.Fatal(err)
			}
			store, err := opencodecredentials.Open(t.Context(), database, opencodecredentials.ReadOnly)
			if err != nil {
				t.Fatal(err)
			}
			selected, readErr := store.Active(t.Context(), integration)
			closeErr := store.Close()
			if readErr != nil || closeErr != nil {
				t.Fatal("read native seed failed")
			}
			value, err := selected.Value.OAuth()
			if err != nil {
				t.Fatal(err)
			}
			if value.Access != seed.Access || value.Refresh != seed.Refresh {
				t.Fatal("native store changed registered JWT sentinel values")
			}
			if strings.Contains(selected.Value.Raw(), host.Access) || strings.Contains(selected.Value.Raw(), host.Refresh) {
				t.Fatal("host fixture credentials reached guest SQLite")
			}
			parts := strings.Split(value.Access, ".")
			claims, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				t.Fatal("decode native fixture JWT failed")
			}
			if !bytes.Contains(claims, []byte("fixture-account")) {
				t.Fatal("guest JWT lost account claims")
			}
		})
	}
}

func TestOpenCodeGuestSentinelsAreBoundedNotParsed(t *testing.T) {
	seed, _ := registeredJWTGuestSeed(t, "openai", "fixture-account")
	for _, value := range []string{"", strings.Repeat("x", oauthgrant.MaxSentinelBytes+1)} {
		bad := seed
		bad.Access = value
		body, err := json.Marshal(OpenCodeGuestRequest{Seeds: []OpenCodeSeed{bad}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeOpenCodeGuestRequest(bytes.NewReader(body)); err == nil {
			t.Fatalf("a sentinel of %d bytes was accepted", len(value))
		}
	}
	body, err := json.Marshal(OpenCodeGuestRequest{Seeds: []OpenCodeSeed{seed}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeOpenCodeGuestRequest(bytes.NewReader(body)); err != nil {
		t.Fatalf("a registered JWT sentinel was refused: %v", err)
	}
}

func TestOpenCodeGuestRegisteredJWTRefreshIsAccepted(t *testing.T) {
	seed, host := registeredJWTGuestSeed(t, "xai", "fixture-account")
	parts := strings.Split(host.Access, ".")
	host.Refresh = parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 64))
	registry, err := oauthgrant.NewSentinelStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pair, err := registry.For("topic-jwt-refresh", "xai", sandbox.TokenShapeJWT, host)
	if err != nil {
		t.Fatal("register JWT refresh fixture failed")
	}
	seed, err = OpenCodeSeedFor(sandbox.OAuthGrant{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "xai"}}, CredentialID: seed.CredentialID, MethodID: seed.Method, AccessSentinel: pair.Access, RefreshSentinel: pair.Refresh, ExpiresAt: seed.Expires})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(seed.Refresh, ".") != 2 || seed.Refresh == host.Refresh || seed.Access == host.Access {
		t.Fatal("JWT refresh sentinel was not forged")
	}
	body, err := json.Marshal(OpenCodeGuestRequest{Seeds: []OpenCodeSeed{seed}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(host.Access)) || bytes.Contains(body, []byte(host.Refresh)) {
		t.Fatal("host fixture JWTs reached helper payload")
	}
	if _, err := DecodeOpenCodeGuestRequest(bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeGuestInlineConfigPreservesUnselectedProvider(t *testing.T) {
	seed := validGuestSeed()
	seed.Integration = "openai"
	grants := []sandbox.OAuthGrant{{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: seed.Integration}}}}
	env := []string{`HOME=/guest`, `OPENCODE_CONFIG_CONTENT={"providers":{"openai":{"settings":{"transport":"websocket","temperature":0.3}},"other":{"settings":{"transport":"websocket"}}},"model":"openai/chosen"}`}
	configured, err := OpenCodeGuestEnvironment(env, grants)
	if err != nil {
		t.Fatal(err)
	}
	if env[1] == configured[1] || configured[0] != env[0] {
		t.Fatal("inline config not composed or unrelated environment changed")
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(configured[1], "OPENCODE_CONFIG_CONTENT=")), &document); err != nil {
		t.Fatal(err)
	}
	providers := document["providers"].(map[string]any)
	if providers["openai"].(map[string]any)["settings"].(map[string]any)["transport"] != "http" || providers["other"].(map[string]any)["settings"].(map[string]any)["transport"] != "websocket" || document["model"] != "openai/chosen" {
		t.Fatal("inline composition changed unselected settings")
	}
}

func TestOpenCodeGuestRejectsSymlinkDirectedWrites(t *testing.T) {
	home := t.TempDir()
	user := filepath.Join(home, "user")
	if err := os.Mkdir(user, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "config")
	if err := os.Symlink(user, link); err != nil {
		t.Fatal(err)
	}
	if err := atomicGuestJSON(filepath.Join(link, "owned.json"), map[string]string{"value": "sentinel"}); err == nil {
		t.Fatal("symlinked parent accepted")
	}
	entries, err := os.ReadDir(user)
	if err != nil || len(entries) != 0 {
		t.Fatal("symlink target changed", err)
	}
}

func TestOpenCodeWorkIsDeclaredOrGranted(t *testing.T) {
	t.Parallel()
	claude := []string{string(protocol.HarnessClaudeCode)}
	openCodeGrant := sandbox.OAuthGrant{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: "anthropic"}}}
	for _, tc := range []struct {
		name     string
		declared []string
		grants   []sandbox.OAuthGrant
		want     bool
	}{
		{"claude-code alone", claude, nil, false},
		{"claude-code with a non-OpenCode grant", claude, []sandbox.OAuthGrant{{Service: "anthropic"}}, false},
		{"default image", nil, nil, true},
		{"declared opencode", []string{string(protocol.HarnessOpenCode)}, nil, true},
		{"OpenCode grant", claude, []sandbox.OAuthGrant{openCodeGrant}, true},
	} {
		if got := OpenCodeWork(tc.declared, tc.grants); got != tc.want {
			t.Errorf("%s: OpenCodeWork = %t, want %t", tc.name, got, tc.want)
		}
	}
}
