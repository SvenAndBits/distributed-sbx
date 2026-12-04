//go:build opencodev2 && microsandbox_ffi_path

package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodetest"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

const (
	proxyProofBudget    = 2 * time.Minute
	proxyProofMemoryMiB = 512
	maxProxyFixtureBody = 64 << 10
)

// Native runtime DNS's semantic loopback alias, also used by runtime grants.
const proxyProofHostAlias = "host.microsandbox.internal"

// Candidate auth constants at 27e883af; also present in native Claude 2.1.296.
const (
	proxyProofAnthropicClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	proxyProofGrantHeader       = "X-Distributed-OAuth-Grant"
)

// This is a pinned real-runtime proof, not a replacement proxy implementation.
// The only network fixture is the inaccessible paid provider. No native/user
// credentials, native server, or installed MSB_HOME are used.
func TestOpenCodeProxyIDTokenUsesExistingResponseSecretContract(t *testing.T) {
	rt, err := setup.LocateRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if rt.Commit != setup.MicrosandboxForkRef {
		t.Fatalf("proxy proof requires pinned runtime %s, found %s", setup.MicrosandboxForkRef, rt.Commit)
	}
	if err := rt.Use(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), proxyProofBudget)
	defer cancel()
	home := t.TempDir()
	storePath := filepath.Join(home, "native.db")
	opencodetest.Store(t, storePath)
	nativeStore, err := opencodecredentials.Open(ctx, storePath, opencodecredentials.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := nativeStore.Close(); err != nil {
			t.Error(err)
		}
	})
	claudeOAuth := sandbox.OAuthService{Source: &sandbox.GrantFile{Path: filepath.Join(home, "claude.credentials"), Object: "claudeAiOauth", Access: "accessToken", Refresh: "refreshToken"}, Fields: sandbox.Fields{Access: "access_token", Refresh: "refresh_token"}}
	store, err := oauthgrant.NewStore(&sandbox.Catalog{Services: map[string]sandbox.Service{"mixed-claude": {OAuth: &claudeOAuth}}}, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	sentinels, err := oauthgrant.NewSentinelStore(home)
	if err != nil {
		t.Fatal(err)
	}
	minted, err := oauthgrant.NewMintStore(home)
	if err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("", "oc-proxy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(socketDir); err != nil {
			t.Error(err)
		}
	})
	socket := filepath.Join(socketDir, "broker.sock")
	t.Setenv("MSB_HOME", filepath.Join(socketDir, "runtime"))
	broker, err := oauthgrant.Listen(ctx, socket, store, sentinels, minted)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- broker.Serve(ctx) }()
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; err != nil {
			t.Error(err)
		}
	})

	var mixedRequests, refreshRequests atomic.Int32
	var forceConflict atomic.Bool
	var mixedOpenCodeID string
	provider := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			t.Error("provider fixture received a non-POST exchange")
		}
		w.Header().Set("Content-Type", "application/json")
		if len(req.Header.Values(proxyProofGrantHeader)) != 0 {
			t.Error("runtime forwarded the private grant marker to the upstream provider")
		}
		access, refresh, account := "fixture-access", "fixture-refresh", "control-account"
		if req.URL.Path == "/mixed" {
			mixedRequests.Add(1)
			var body struct {
				Code      string `json:"code"`
				Refresh   string `json:"refresh_token"`
				GrantType string `json:"grant_type"`
			}
			if err := json.NewDecoder(io.LimitReader(req.Body, maxProxyFixtureBody)).Decode(&body); err != nil {
				t.Error(err)
				http.Error(w, "invalid fixture exchange", http.StatusBadRequest)
				return
			}
			switch {
			case body.Code == "opencode-first":
				access, refresh, account = "opencode-access-1", "opencode-refresh-1", "opencode-account"
			case body.Code == "claude-first":
				access, refresh, account = "claude-access-1", "claude-refresh-1", "claude-account"
			case body.GrantType == "refresh_token" && body.Refresh == "opencode-refresh-1":
				refreshRequests.Add(1)
				access, refresh, account = "opencode-access-2", "opencode-refresh-2", "opencode-account"
			case body.GrantType == "refresh_token" && body.Refresh == "claude-refresh-1":
				refreshRequests.Add(1)
				access, refresh, account = "claude-access-2", "claude-refresh-2", "claude-account"
			case body.GrantType == "refresh_token" && body.Refresh == "opencode-refresh-2" && forceConflict.Load():
				refreshRequests.Add(1)
				// An external native writer rotates the bound row after the proxy
				// acquired its lease. The consumed HTTP result must fail CAS, not
				// overwrite this update or be replayed by the runtime.
				before, err := nativeStore.Bound(ctx, mixedOpenCodeID, "anthropic")
				if err != nil {
					t.Error(err)
					return
				}
				value, err := before.Value.WithTokens("external-access", "external-refresh", 0)
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := nativeStore.CompareAndSwapValue(ctx, before, value); err != nil {
					t.Error(err)
					return
				}
				access, refresh, account = "consumed-conflict-access", "consumed-conflict-refresh", "opencode-account"
			default:
				t.Error("upstream received an unknown fixture credential or flow")
				http.Error(w, "unknown fixture exchange", http.StatusUnauthorized)
				return
			}
		}
		response := map[string]any{"access_token": access, "refresh_token": refresh, "expires_in": 3600, "account": map[string]string{"id": account}}
		if req.URL.Path != "/mixed" {
			response["id_token"] = "fixture-private-id-token"
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}))
	listener, err := ListenHostAlias(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	provider.Listener = listener
	provider.StartTLS()
	t.Cleanup(provider.Close)
	u, err := url.Parse(provider.URL)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "https://" + proxyProofHostAlias + ":" + u.Port()
	var grants []microsandbox.OAuthSecretConfig
	composed := map[string]sandbox.OAuthGrant{}
	for _, name := range []string{"baseline", "protected", "mixed-claude", "mixed-opencode"} {
		var grant sandbox.OAuthGrant
		if name == "mixed-claude" {
			grant, err = oauthgrant.Compose(ctx, "tpc_proof", name, claudeOAuth, store, sentinels, socket)
		} else {
			integration, method := "openai", "chatgpt-headless"
			if name == "mixed-opencode" {
				integration, method = "anthropic", "claude-max"
			}
			binding, selectErr := oauthgrant.SelectOpenCode(ctx, storePath, integration, method)
			if selectErr != nil {
				t.Fatal(selectErr)
			}
			oauth := sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: integration, Method: method}, Fields: sandbox.Fields{Access: "access_token", Refresh: "refresh_token"}}
			grant, err = oauthgrant.ComposeOpenCode(ctx, "tpc_proof", name, oauth, binding, store, sentinels, socket)
		}
		if err != nil {
			t.Fatal(err)
		}
		composed[name] = grant
		if name == "mixed-opencode" {
			mixedOpenCodeID = grant.CredentialID
		}
		fields := []string{}
		if name == "protected" {
			fields = []string{"id_token"}
		}
		tokenPath := name
		if strings.HasPrefix(name, "mixed-") {
			tokenPath = "mixed"
		}
		grants = append(grants, microsandbox.OAuthSecretConfig{BrokerEndpoint: socket, GrantID: grant.ID, TokenEndpoint: endpoint + "/" + tokenPath, PollEndpoint: endpoint + "/poll-" + name, PollSecretFields: fields, InjectHosts: []string{proxyProofHostAlias}, AccessTokenField: "access_token", RefreshTokenField: "refresh_token", AccessEnvVar: "ACCESS_" + strings.ReplaceAll(name, "-", "_"), RefreshEnvVar: "REFRESH_" + strings.ReplaceAll(name, "-", "_"), AccessSentinel: grant.AccessSentinel, RefreshSentinel: grant.RefreshSentinel, RequireGrantMarker: grant.OAuth.OpenCode != nil && grant.OAuth.OpenCode.Integration == "anthropic"})
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	// verify_upstream=false and wget's certificate bypass apply only to this
	// loopback provider fixture; production guest trust remains unchanged.
	script := fmt.Sprintf(`set -eu; for path in baseline protected; do printf '%%s\n' "$path"; wget -qO- --no-check-certificate --post-data='{"grant_type":"authorization_code","code":"fixture"}' '%s/'"$path"; printf '\n'; done`, endpoint)
	verify := false
	guest, err := microsandbox.CreateSandbox(ctx, "credential-proof", microsandbox.WithImage("docker.io/library/alpine:3.24.4"), microsandbox.WithMemory(proxyProofMemoryMiB), microsandbox.WithNetwork(&microsandbox.NetworkConfig{HostAliasIPv4Ports: []uint16{uint16(port)}, Rules: []microsandbox.PolicyRule{{Action: microsandbox.PolicyActionAllow, Direction: microsandbox.PolicyDirectionEgress, Destination: "host"}}, TLS: &microsandbox.TLSConfig{InterceptedPorts: []uint16{uint16(port)}, VerifyUpstream: &verify}}), microsandbox.WithOAuthSecrets(grants...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), proxyProofBudget)
		defer cancel()
		if err := guest.Stop(cleanup); err != nil {
			t.Error(err)
		}
		if err := guest.Close(); err != nil {
			t.Error(err)
		}
		if err := microsandbox.RemoveSandbox(cleanup, "credential-proof"); err != nil {
			t.Error(err)
		}
	})
	out, err := guest.Exec(ctx, "/bin/sh", []string{"-c", script})
	if err != nil {
		t.Fatal(err)
	}
	if out.ExitCode() != 0 {
		t.Fatalf("provider fixture request exited %d: %s %s", out.ExitCode(), out.Stdout(), out.Stderr())
	}
	parts := strings.Split(out.Stdout(), "protected\n")
	if len(parts) != 2 {
		t.Fatalf("guest returned no two response fixtures: %s", out.Stdout())
	}
	if !strings.Contains(parts[0], "fixture-private-id-token") {
		t.Fatal("baseline did not prove unmapped ID token forwarding")
	}
	if strings.Contains(parts[1], "fixture-private-id-token") || strings.Contains(parts[1], "fixture-access") || strings.Contains(parts[1], "fixture-refresh") {
		t.Fatalf("configured response field leaked a provider token: %s", parts[1])
	}
	var protected struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(parts[1])), &protected); err != nil {
		t.Fatal(err)
	}
	if protected.IDToken == "" || !strings.HasPrefix(protected.IDToken, "$MSB_OAUTH_POLL_") {
		t.Fatal("ID token was not replaced by the runtime's response-field sentinel")
	}
	exchange := func(t *testing.T, name, code, refresh string, marked, success bool) {
		t.Helper()
		body := map[string]string{"grant_type": "authorization_code", "code": code, "client_id": proxyProofAnthropicClientID, "state": "fixture-state", "code_verifier": "fixture-verifier", "redirect_uri": "https://platform.claude.com/oauth/code/callback"}
		if refresh != "" {
			body = map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": proxyProofAnthropicClientID}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		header := ""
		if marked {
			header = fmt.Sprintf("--header='%s: %s'", proxyProofGrantHeader, composed[name].AccessSentinel)
		}
		request := fmt.Sprintf("wget -qO- --no-check-certificate %s --post-data='%s' '%s/mixed'", header, raw, endpoint)
		result, err := guest.Exec(ctx, "/bin/sh", []string{"-c", request})
		if err != nil {
			t.Fatal(err)
		}
		if success && result.ExitCode() != 0 {
			t.Fatalf("accepted mixed-harness exchange failed: %s", result.Stderr())
		}
		if !success && result.ExitCode() == 0 {
			t.Fatal("stale refresh result was accepted")
		}
		for _, secret := range []string{"opencode-access-", "opencode-refresh-", "claude-access-", "claude-refresh-", "external-access", "external-refresh", "consumed-conflict-"} {
			if strings.Contains(result.Stdout(), secret) || strings.Contains(result.Stderr(), secret) {
				t.Fatal("runtime released a real provider credential to the guest")
			}
		}
		if success {
			var answer struct {
				Access  string `json:"access_token"`
				Refresh string `json:"refresh_token"`
				Account struct {
					ID string `json:"id"`
				} `json:"account"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(result.Stdout())), &answer); err != nil {
				t.Fatal(err)
			}
			want := composed[name]
			if answer.Access != want.AccessSentinel || answer.Refresh != want.RefreshSentinel {
				t.Fatal("response used the other harness's grant sentinels")
			}
			account := strings.TrimPrefix(name, "mixed-") + "-account"
			if answer.Account.ID != account {
				t.Fatal("provider account metadata crossed harnesses")
			}
		}
	}
	assertHostGrants := func(t *testing.T, opencodeAccess, opencodeRefresh, claudeAccess, claudeRefresh string) {
		t.Helper()
		credential, err := nativeStore.Bound(ctx, mixedOpenCodeID, "anthropic")
		if err != nil {
			t.Fatal(err)
		}
		oauth, err := credential.Value.OAuth()
		if err != nil || oauth.Access != opencodeAccess || oauth.Refresh != opencodeRefresh {
			t.Fatal("OpenCode SQLite authority was not updated correctly", err)
		}
		body, err := os.ReadFile(claudeOAuth.Source.Path)
		if err != nil {
			t.Fatal(err)
		}
		var claude struct {
			OAuth struct {
				Access  string `json:"accessToken"`
				Refresh string `json:"refreshToken"`
			} `json:"claudeAiOauth"`
		}
		if err := json.Unmarshal(body, &claude); err != nil {
			t.Fatal(err)
		}
		if claude.OAuth.Access != claudeAccess || claude.OAuth.Refresh != claudeRefresh {
			t.Fatal("Claude file authority was not updated correctly")
		}
	}
	t.Run("MarkedOpenCodeAndUnmarkedClaudeFirstLogin", func(t *testing.T) {
		// Marked OpenCode is deliberately first; an ordering-based default would
		// write its tokens into the Claude file and fail the independent checks.
		exchange(t, "mixed-opencode", "opencode-first", "", true, true)
		if _, err := os.Stat(claudeOAuth.Source.Path); !os.IsNotExist(err) {
			t.Fatal("OpenCode login wrote Claude's credential file")
		}
		exchange(t, "mixed-claude", "claude-first", "", false, true)
		if mixedRequests.Load() != 2 {
			t.Fatal("first login did not reach the provider exactly once per harness")
		}
		assertHostGrants(t, "opencode-access-1", "opencode-refresh-1", "claude-access-1", "claude-refresh-1")
	})
	if t.Failed() {
		return
	} // Dependent refresh assertions require both completed logins.
	t.Run("SentinelRefreshKeepsAuthoritiesSeparate", func(t *testing.T) {
		exchange(t, "mixed-opencode", "", composed["mixed-opencode"].RefreshSentinel, false, true)
		exchange(t, "mixed-claude", "", composed["mixed-claude"].RefreshSentinel, false, true)
		if refreshRequests.Load() != 2 {
			t.Fatal("refresh lease replayed a provider request")
		}
		assertHostGrants(t, "opencode-access-2", "opencode-refresh-2", "claude-access-2", "claude-refresh-2")
	})
	if t.Failed() {
		return
	} // The CAS conflict fixture requires the newly rotated token.
	t.Run("NativeWriterConflictNeverReplaysConsumedRefresh", func(t *testing.T) {
		forceConflict.Store(true)
		exchange(t, "mixed-opencode", "", composed["mixed-opencode"].RefreshSentinel, false, false)
		if refreshRequests.Load() != 3 {
			t.Fatal("runtime replayed a consumed refresh after CAS conflict")
		}
		assertHostGrants(t, "external-access", "external-refresh", "claude-access-2", "claude-refresh-2")
	})
}
