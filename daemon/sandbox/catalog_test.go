package sandbox

import (
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestDefaultCatalog(t *testing.T) {
	cat, err := DefaultCatalog()
	if err != nil {
		t.Fatalf("the embedded catalog must load: %v", err)
	}
	if len(cat.Services) != 11 {
		t.Errorf("the embedded catalog has %d services; want eleven", len(cat.Services))
	}
	standard := Fields{Access: "access_token", Refresh: "refresh_token"}
	for _, tc := range []struct {
		name          string
		env           string // set on the static entries
		tokenEndpoint string // set on the oauth entries
		flow          string // "" is the code flow
		device        *DeviceFlow
		tokenShape    string // "" is an opaque sentinel
		fields        Fields
		network       []string
		inject        []Inject
		source        *GrantFile
		seed          []Seed
		opencode      *OpenCodeCredential
		mint          []MintEndpoint
		mintPort      int // the port the single mint entry resolves to, if any
	}{
		{
			name:          "anthropic",
			tokenEndpoint: "https://platform.claude.com/v1/oauth/token",
			fields:        standard,
			network:       []string{"downloads.claude.ai"},
			inject:        []Inject{{Domain: "api.anthropic.com", Scheme: SchemeBearer}},
			source: &GrantFile{
				Native: "claude-code",
				Path:   "~/.claude/.credentials.json", Object: "claudeAiOauth",
				Access: "accessToken", Refresh: "refreshToken", Expires: "expiresAt",
				// The rest of the login Claude Code writes, and the only fields
				// of this object a guest may be seeded with.
				Scopes: "scopes",
				Carry:  []string{"scopes", "subscriptionType", "rateLimitTier", "refreshTokenExpiresAt"},
			},
			// The one endpoint in the catalog that hands the guest a secret
			// nothing knew about beforehand: Claude Code's `setup-token`
			// creates a long-lived API key from the OAuth session.
			mint: []MintEndpoint{{
				Host: "api.anthropic.com", Path: "/api/oauth/claude_cli/create_api_key",
				Field: "raw_key",
			}},
			// Absent, which is 443 — the port api.anthropic.com is already
			// opened on for being an inject domain.
			mintPort: 443,
			// Claude Code uses only its own Anthropic credential authority.
			seed: []Seed{
				{
					Path: "~/.claude/.credentials.json", Object: "claudeAiOauth",
					Access: "accessToken", Refresh: "refreshToken", Expires: "expiresAt",
				},
			},
		},
		{
			name: "opencode-anthropic", tokenEndpoint: "https://platform.claude.com/v1/oauth/token", fields: standard,
			inject:   []Inject{{Domain: "api.anthropic.com", Scheme: SchemeBearer}},
			opencode: &OpenCodeCredential{Integration: "anthropic", Method: "claude-max", Carry: []string{"scopes"}},
		},
		{
			// A device flow whose poll answers with two more secrets than the
			// tokens, and whose access token the client decodes.
			name:          "openai",
			tokenEndpoint: "https://auth.openai.com/oauth/token",
			flow:          FlowDevice,
			device: &DeviceFlow{
				CodeEndpoint: "https://auth.openai.com/api/accounts/deviceauth/usercode",
				PollEndpoint: "https://auth.openai.com/api/accounts/deviceauth/token",
				PollSecrets:  []string{"authorization_code", "code_verifier", "id_token"},
			},
			tokenShape: TokenShapeJWT,
			fields:     standard,
			inject: []Inject{
				{Domain: "chatgpt.com", Scheme: SchemeBearer},
				{Domain: "api.openai.com", Scheme: SchemeBearer},
			},
			opencode: &OpenCodeCredential{Integration: "openai", Method: "chatgpt-headless", Methods: []string{"chatgpt-headless", "chatgpt-browser"}, Carry: []string{"accountID"}},
		},
		{
			// The no-refresh flavor: one token in both roles, and the poll
			// endpoint is the token endpoint.
			name:          "github-copilot",
			tokenEndpoint: "https://github.com/login/oauth/access_token",
			flow:          FlowDevice,
			device: &DeviceFlow{
				CodeEndpoint: "https://github.com/login/device/code",
				PollEndpoint: "https://github.com/login/oauth/access_token",
			},
			fields:   Fields{Access: "access_token", Refresh: "access_token"},
			inject:   []Inject{{Domain: "api.githubcopilot.com", Scheme: SchemeBearer}, {Domain: "api.github.com", Scheme: SchemeBearer}},
			opencode: &OpenCodeCredential{Integration: "github-copilot", Method: "device", Carry: []string{"apiEndpoint"}},
		},
		{
			name:          "xai",
			tokenEndpoint: "https://auth.x.ai/oauth2/token",
			flow:          FlowDevice,
			device: &DeviceFlow{
				CodeEndpoint: "https://auth.x.ai/oauth2/device/code",
				PollEndpoint: "https://auth.x.ai/oauth2/token",
				PollSecrets:  []string{"id_token"},
			},
			tokenShape: TokenShapeJWT,
			fields:     standard,
			inject:     []Inject{{Domain: "api.x.ai", Scheme: SchemeBearer}},
			opencode:   &OpenCodeCredential{Integration: "xai", Method: "device"},
		},
		{
			name:          "opencode",
			tokenEndpoint: "https://console.opencode.ai/auth/device/token",
			fields:        standard,
			inject:        []Inject{{Domain: "console.opencode.ai", Scheme: SchemeBearer}},
		},
		{
			// github is the repo service — git and gh — not a model provider.
			name: "github",
			env:  "GITHUB_TOKEN",
			// No scheme: the token is substituted where it appears, git and gh
			// carry it themselves.
			inject: []Inject{{Domain: "github.com"}, {Domain: "api.github.com"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, ok := cat.Services[tc.name]
			if !ok {
				t.Fatalf("%s is missing from the embedded catalog", tc.name)
			}
			if !reflect.DeepEqual(svc.Network.Allow, tc.network) {
				t.Errorf("network.allow = %v; want %v", svc.Network.Allow, tc.network)
			}
			var inject []Inject
			if tc.env != "" {
				if svc.Static == nil {
					t.Fatalf("%s must be a static value", tc.name)
				}
				if svc.Static.Env != tc.env {
					t.Errorf("env = %q; want %q", svc.Static.Env, tc.env)
				}
				inject = svc.Static.Inject
			} else {
				if svc.OAuth == nil {
					t.Fatalf("%s must be an oauth grant", tc.name)
				}
				if svc.OAuth.TokenEndpoint != tc.tokenEndpoint {
					t.Errorf("tokenEndpoint = %q; want %q", svc.OAuth.TokenEndpoint, tc.tokenEndpoint)
				}
				if svc.OAuth.Flow != tc.flow {
					t.Errorf("flow = %q; want %q", svc.OAuth.Flow, tc.flow)
				}
				if !reflect.DeepEqual(svc.OAuth.Device, tc.device) {
					t.Errorf("device = %+v; want %+v", svc.OAuth.Device, tc.device)
				}
				if svc.OAuth.TokenShape != tc.tokenShape {
					t.Errorf("tokenShape = %q; want %q", svc.OAuth.TokenShape, tc.tokenShape)
				}
				if svc.OAuth.Fields != tc.fields {
					t.Errorf("fields = %+v; want %+v", svc.OAuth.Fields, tc.fields)
				}
				if !reflect.DeepEqual(svc.OAuth.Source, tc.source) {
					t.Errorf("source = %+v; want %+v", svc.OAuth.Source, tc.source)
				}
				if !reflect.DeepEqual(svc.OAuth.OpenCode, tc.opencode) {
					t.Errorf("native credential declaration = %+v; want %+v", svc.OAuth.OpenCode, tc.opencode)
				}
				if !reflect.DeepEqual(svc.OAuth.Mint, tc.mint) {
					t.Errorf("mint = %+v; want %+v", svc.OAuth.Mint, tc.mint)
				}
				if len(tc.mint) == 1 && svc.OAuth.Mint[0].TCPPort() != tc.mintPort {
					t.Errorf("mint port = %d; want %d", svc.OAuth.Mint[0].TCPPort(), tc.mintPort)
				}
				if !reflect.DeepEqual(svc.OAuth.Seed, tc.seed) {
					t.Errorf("seed = %+v; want %+v", svc.OAuth.Seed, tc.seed)
				}
				inject = svc.OAuth.Inject
			}
			if !reflect.DeepEqual(inject, tc.inject) {
				t.Errorf("inject = %+v; want %+v", inject, tc.inject)
			}
		})
	}
}

// TestClaudeDesktopIsNetworkOnlyAndOpensTheClaudeLoginsHosts pins the
// provisional destination list (IDL 0114): the hosts the anthropic login opens
// for a topic that declares claude-code, as ordinary egress with no credential.
func TestClaudeDesktopIsNetworkOnlyAndOpensTheClaudeLoginsHosts(t *testing.T) {
	cat, err := DefaultCatalog()
	if err != nil {
		t.Fatalf("the embedded catalog must load: %v", err)
	}
	svc, ok := cat.Services[ClaudeDesktopService]
	if !ok {
		t.Fatalf("%s is missing from the embedded catalog", ClaudeDesktopService)
	}
	if svc.Static != nil || svc.OAuth != nil || svc.Refused != "" {
		t.Fatalf("%s must carry no credential: %+v", ClaudeDesktopService, svc)
	}
	anthropic := cat.Services["anthropic"]
	want := slices.Clone(anthropic.Network.Allow)
	for _, inject := range anthropic.OAuth.Inject {
		want = append(want, inject.Domain)
	}
	for _, endpoint := range anthropic.OAuth.Endpoints() {
		parsed, err := url.Parse(endpoint)
		if err != nil {
			t.Fatalf("anthropic endpoint %q: %v", endpoint, err)
		}
		want = append(want, parsed.Host)
	}
	slices.Sort(want)
	want = slices.Compact(want)
	got, err := cat.ClaudeDesktopHosts()
	if err != nil {
		t.Fatalf("ClaudeDesktopHosts: %v", err)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("claude-desktop hosts = %v; want the anthropic login's %v", got, want)
	}
}

// TestClaudeDesktopHostsFailWithoutTheEntry: a switch that is on and finds no
// hosts fails rather than booting a guest that silently lacks them.
func TestClaudeDesktopHostsFailWithoutTheEntry(t *testing.T) {
	if _, err := (&Catalog{Services: map[string]Service{}}).ClaudeDesktopHosts(); err == nil {
		t.Fatal("a catalog without the claude-desktop entry must not answer hosts")
	}
}

// TestGitHubCopilotIsTheNoRefreshFlavor: the catalog says "this provider issues
// nothing to refresh with" by naming one response field in both roles, and the
// only thing in Go that reads that is NoRefresh. Asserted here so the entry and
// the predicate cannot drift into agreeing about nothing.
func TestGitHubCopilotIsTheNoRefreshFlavor(t *testing.T) {
	cat, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	copilot := cat.Services["github-copilot"].OAuth
	if copilot == nil {
		t.Fatal("precondition: github-copilot must be an oauth grant")
	}
	if !copilot.NoRefresh() {
		t.Errorf("github-copilot has a refresh grant: fields = %+v", copilot.Fields)
	}
	for _, name := range []string{"anthropic", "openai", "xai"} {
		if cat.Services[name].OAuth.NoRefresh() {
			t.Errorf("%s reads as having no refresh grant", name)
		}
	}
}

// TestDefaultCatalogRefusesWhatNoProxyCanBroker: the three providers whose
// credential a proxy cannot stand in for are in the catalog as refusals, each
// carrying the reason a project sees, and each carrying nothing else — a
// refused entry that also opened egress or named a credential would be an entry
// that says no and grants something anyway.
func TestDefaultCatalogRefusesWhatNoProxyCanBroker(t *testing.T) {
	cat, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for name, reason := range map[string]string{
		"amazon-bedrock": "SigV4",
		"google-vertex":  "application-default credentials",
		"digitalocean":   "browser URL fragment",
	} {
		t.Run(name, func(t *testing.T) {
			svc, ok := cat.Services[name]
			if !ok {
				t.Fatalf("%s is missing from the embedded catalog", name)
			}
			if !strings.Contains(svc.Refused, reason) {
				t.Errorf("refused = %q; want it saying why (%q)", svc.Refused, reason)
			}
			if svc.Static != nil || svc.OAuth != nil || len(svc.Network.Allow) != 0 {
				t.Errorf("%s is refused and still grants something: %+v", name, svc)
			}
		})
	}
}

func testCatalogDocument(t *testing.T, body string) (*Catalog, error) {
	t.Helper()
	var cat Catalog
	if err := decodeStrict([]byte(body), &cat); err != nil {
		return nil, err
	}
	return &cat, cat.Validate()
}

func TestCatalogDocumentRejects(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{
			"an unknown key",
			"services:\n  acme:\n    static:\n      env: ACME_TOKEN\n      domains: [api.acme.dev]\n",
			"field domains",
		},
		{
			"a carried field that is the access key",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://acme.dev/oauth/token\n" +
				"      inject: [{ domain: api.acme.dev, scheme: bearer }]\n" +
				"      fields: { access: access_token, refresh: refresh_token }\n" +
				"      source: { path: ~/.acme/c.json, object: oauth, access: access, refresh: refresh, expires: expires, carry: [access] }\n",
			`carry[0]: "access" is the access key and is never carried`,
		},
		{
			"a carried field that is the expires key",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://acme.dev/oauth/token\n" +
				"      inject: [{ domain: api.acme.dev, scheme: bearer }]\n" +
				"      fields: { access: access_token, refresh: refresh_token }\n" +
				"      source: { path: ~/.acme/c.json, object: oauth, access: access, refresh: refresh, expires: expires, carry: [scopes, expires] }\n",
			`carry[1]: "expires" is the expires key and is never carried`,
		},
		{
			"a carried field that is blank",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://acme.dev/oauth/token\n" +
				"      inject: [{ domain: api.acme.dev, scheme: bearer }]\n" +
				"      fields: { access: access_token, refresh: refresh_token }\n" +
				"      source: { path: ~/.acme/c.json, object: oauth, access: access, refresh: refresh, carry: [scopes, \"  \"] }\n",
			"carry[1]: is empty",
		},
		{
			"a carried field named twice",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://acme.dev/oauth/token\n" +
				"      inject: [{ domain: api.acme.dev, scheme: bearer }]\n" +
				"      fields: { access: access_token, refresh: refresh_token }\n" +
				"      source: { path: ~/.acme/c.json, object: oauth, access: access, refresh: refresh, carry: [scopes, scopes] }\n",
			`carry[1]: "scopes" is named twice`,
		},
		{
			"a scopes field that is the refresh key",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://acme.dev/oauth/token\n" +
				"      inject: [{ domain: api.acme.dev, scheme: bearer }]\n" +
				"      fields: { access: access_token, refresh: refresh_token }\n" +
				"      source: { path: ~/.acme/c.json, object: oauth, access: access, refresh: refresh, scopes: refresh }\n",
			`scopes: "refresh" is the refresh key`,
		},
		{
			"neither static, oauth, refused nor network-only",
			"services:\n  acme: {}\n",
			"services.acme: is neither static, oauth, refused nor network-only",
		},
		{
			"a refused service that also carries a credential",
			"services:\n  acme:\n    refused: \"nothing crosses the proxy\"\n    static:\n      env: ACME_TOKEN\n      inject: [{ domain: api.acme.dev }]\n",
			"services.acme: is refused and also carries a credential",
		},
		{
			"a refused service whose reason is blank",
			"services:\n  acme:\n    refused: \"   \"\n",
			"services.acme.refused: is blank",
		},
		{
			"a refused service that also opens the network",
			"services:\n  acme:\n    refused: \"nothing crosses the proxy\"\n    network:\n      allow: [api.acme.dev]\n",
			"services.acme: is refused and also allows network",
		},
		{
			"a seed constant standing where a mapped value goes",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
      seed:
        - path: ~/.acme/credentials.json
          object: oauth
          access: access
          refresh: refresh
          expires: expires
          fields: { expires: "0" }
`,
			"seed[0].fields[expires]: conflicts with the expires token mapping",
		},
		{
			"a seed constant with no value",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
      seed:
        - path: ~/.acme/credentials.json
          object: oauth
          access: access
          refresh: refresh
          fields: { type: "" }
`,
			"seed[0].fields[type]: is empty",
		},
		{
			"both static and oauth",
			`
services:
  acme:
    static:
      env: ACME_TOKEN
      inject: [{ domain: api.acme.dev }]
    oauth:
      tokenEndpoint: https://acme.dev/oauth/token
      inject: [{ domain: api.acme.dev }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"a service is one or the other",
		},
		{
			"a static value that can travel nowhere",
			"services:\n  acme:\n    static:\n      env: ACME_TOKEN\n      inject: []\n",
			"services.acme.static.inject: no domains",
		},
		{
			"a static env that is not an env name",
			"services:\n  acme:\n    static:\n      env: acme token\n      inject: [{ domain: api.acme.dev }]\n",
			"services.acme.static.env:",
		},
		{
			"a scheme that is a misspelling",
			"services:\n  acme:\n    static:\n      env: ACME_TOKEN\n      inject: [{ domain: api.acme.dev, scheme: barer }]\n",
			`inject[0].scheme: "barer" is not a scheme`,
		},
		{
			"a domain that is not a hostname",
			"services:\n  acme:\n    static:\n      env: ACME_TOKEN\n      inject: [{ domain: \"https://api.acme.dev\" }]\n",
			"services.acme.static.inject[0].domain:",
		},
		{
			"an injection domain that is an IP address",
			"services:\n  acme:\n    static:\n      env: ACME_TOKEN\n      inject: [{ domain: 192.0.2.1 }]\n",
			"services.acme.static.inject[0].domain: 192.0.2.1 is an IP address",
		},
		{
			"a network-only destination that is an IP address",
			"services:\n  acme:\n    network:\n      allow: [192.0.2.1]\n    static:\n      env: ACME_TOKEN\n      inject: [{ domain: api.acme.dev }]\n",
			"services.acme.network.allow[0]: 192.0.2.1 is an IP address",
		},
		{
			"a token endpoint that is not https",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: http://acme.dev/oauth/token\n      inject: [{ domain: api.acme.dev }]\n      fields: { access: a, refresh: r }\n      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }\n",
			"tokenEndpoint:",
		},
		{
			"an IPv4 token endpoint",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://192.0.2.1:8443/oauth/token\n      inject: [{ domain: api.acme.dev, scheme: bearer }]\n      fields: { access: a, refresh: r }\n      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }\n",
			"tokenEndpoint: 192.0.2.1:8443 is an IP address",
		},
		{
			"an IPv6 token endpoint",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: \"https://[2001:db8::1]/oauth/token\"\n      inject: [{ domain: api.acme.dev, scheme: bearer }]\n      fields: { access: a, refresh: r }\n      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }\n",
			"tokenEndpoint: [2001:db8::1] is an IP address",
		},
		{
			"an oauth injection without its bearer scheme",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://acme.dev/oauth/token\n      inject: [{ domain: api.acme.dev }]\n      fields: { access: access_token, refresh: refresh_token }\n      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }\n",
			`inject[0].scheme: OAuth injection requires "bearer"`,
		},
		{
			"an oauth grant with no refresh field",
			"services:\n  acme:\n    oauth:\n      tokenEndpoint: https://acme.dev/oauth/token\n      inject: [{ domain: api.acme.dev, scheme: bearer }]\n      fields: { access: access_token, refresh: \"\" }\n      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }\n",
			"fields: access and refresh both name a response field",
		},
		{
			"a seed with no token mapping",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
      seed:
        - path: ~/.acme/credentials.json
`,
			"seed[0].",
		},
		{
			"a flow that is not a flow",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: pkce
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.flow: \"pkce\" is not a flow",
		},
		{
			"a device flow with no device endpoints",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device: is required when flow is \"device\"",
		},
		{
			"device endpoints under a code flow",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device: is only for flow \"device\"",
		},
		{
			"a code endpoint that is not https",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      device:
        codeEndpoint: http://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device.codeEndpoint: \"http://auth.acme.dev/device/code\" is not an https URL",
		},
		{
			"a poll endpoint that is an IP address",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://192.0.2.1/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device.pollEndpoint: 192.0.2.1 is an IP address",
		},
		{
			"a code endpoint that is also the token endpoint",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      device:
        codeEndpoint: https://auth.acme.dev/oauth/token
        pollEndpoint: https://auth.acme.dev/poll
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device.codeEndpoint: is also the token endpoint",
		},
		{
			"a code endpoint that is also the poll endpoint",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/device/code
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device.codeEndpoint: is also the poll endpoint",
		},
		{
			"a mint endpoint with no host",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: "", path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.mint[0].host: is empty",
		},
		{
			"a mint endpoint whose host is a URL",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: "https://api.acme.dev", path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].host: "https://api.acme.dev" is not a bare hostname`,
		},
		{
			"a mint endpoint whose host is a domain suffix",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: ".acme.dev", path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].host: ".acme.dev" is a domain suffix`,
		},
		{
			// A KELVIN SIGN, which Go's EqualFold folds to `k` and the runtime's
			// eq_ignore_ascii_case does not. Left to the reachability check
			// alone this host *matches* the inject domain below and matches
			// nothing in the runtime — the catalog looser than the thing it
			// models. The expectation names the hostname rule rather than the
			// reachability one, because an ASCII spelling of this host would be
			// refused by reachability and would prove nothing about folding.
			"a mint endpoint whose host is not a hostname",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: kpi.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: "\u212Api.acme.dev", path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.mint[0].host: \u212Api.acme.dev is not a hostname",
		},
		{
			"a mint endpoint whose host carries a port",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: "api.acme.dev:443", path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].host: "api.acme.dev:443" is not a bare hostname`,
		},
		{
			"a mint endpoint path that is not a path",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].path: "v1/keys" does not start with /`,
		},
		{
			"a mint endpoint path carrying a query",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: "/v1/keys?create=1", field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].path: "/v1/keys?create=1" carries a query string`,
		},
		{
			// The runtime compares a request target byte for byte and first
			// refuses any it would have to normalise, so a configured path
			// carrying a doubled slash is one no request can ever be matched
			// against — an entry that reads as correct and never fires.
			"a mint endpoint whose path is not already normalised",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: "/v1//keys", field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].path: "/v1//keys" has an empty segment`,
		},
		{
			"a mint endpoint whose path has a dot segment",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: "/v1/../keys", field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].path: "/v1/../keys" has a ".." segment`,
		},
		{
			"a mint endpoint whose path is percent-encoded",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: "/v1/%6Beys", field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].path: "/v1/%6Beys" contains '%' at byte 4`,
		},
		{
			// Neither endpoint is reachable: every target that matches one
			// byte for byte is equivalent to the other, and the runtime fails
			// a request that matches two endpoints equivalently rather than
			// guessing which route the upstream host means.
			"two endpoints that differ only by a trailing slash",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://api.acme.dev/v1/keys/
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0]: "/v1/keys" is the same path as tokenEndpoint's "/v1/keys/"`,
		},
		{
			// The proxy handles a target that is the token endpoint as a token
			// exchange and never asks whether it is also a mint endpoint, so
			// the mint entry here never fires.
			"a mint endpoint that is the token endpoint",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://api.acme.dev/v1/keys
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0]: "/v1/keys" is the same target as tokenEndpoint's`,
		},
		{
			// `mint_match` takes the first entry it finds, so the second is
			// dead however different its field.
			"two mint endpoints on one URL",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key }
        - { host: api.acme.dev, path: /v1/keys, field: other_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[1]: "/v1/keys" is the same target as mint[0]'s`,
		},
		{
			// The device pair is compared as URL strings elsewhere, so an
			// explicit :443 slips past that check and lands on this one — the
			// runtime resolves both to one endpoint and the code endpoint is
			// shadowed.
			"a device code endpoint that is the token endpoint on an explicit port",
			`
services:
  acme:
    oauth:
      flow: device
      tokenEndpoint: https://auth.acme.dev/oauth/token
      device:
        codeEndpoint: https://auth.acme.dev:443/oauth/token
        pollEndpoint: https://auth.acme.dev/oauth/poll
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.device.codeEndpoint: "/oauth/token" is the same target as tokenEndpoint's`,
		},
		{
			// The token endpoint carries no query, so it matches every target
			// on its path — the device code request's included, whose query is
			// stripped before the comparison — and it is resolved first. The
			// code endpoint never fires.
			"a device code endpoint a query does not separate from the token endpoint",
			`
services:
  acme:
    oauth:
      flow: device
      tokenEndpoint: https://auth.acme.dev/oauth/token
      device:
        codeEndpoint: https://auth.acme.dev/oauth/token?type=device
        pollEndpoint: https://auth.acme.dev/oauth/poll
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.tokenEndpoint: "/oauth/token" is reached at every target device.codeEndpoint's "/oauth/token?type=device" is`,
		},
		{
			// The same pair a trailing slash apart is worse: the token endpoint
			// reports an equivalent match, which fails the request rather than
			// resolving it, so neither endpoint is reachable.
			"a device code endpoint equivalent to the token endpoint despite its query",
			`
services:
  acme:
    oauth:
      flow: device
      tokenEndpoint: https://auth.acme.dev/oauth/token
      device:
        codeEndpoint: https://auth.acme.dev/oauth/token/?type=device
        pollEndpoint: https://auth.acme.dev/oauth/poll
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.device.codeEndpoint: "/oauth/token/?type=device" is the same path as tokenEndpoint's "/oauth/token"`,
		},
		{
			// `equivalent_endpoint` scans mint entries too and returns on the
			// first equivalent match whatever else matched exactly, so this
			// pair takes the token endpoint's own refresh down with it.
			"a mint endpoint equivalent to a query-carrying token endpoint",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://api.acme.dev/v1/keys/?tenant=a
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0]: "/v1/keys" is the same path as tokenEndpoint's "/v1/keys/?tenant=a"`,
		},
		{
			"two endpoints that differ only by letter case",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://api.acme.dev/v1/Keys
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0]: "/v1/keys" is the same path as tokenEndpoint's "/v1/Keys"`,
		},
		{
			"a mint endpoint that names no field",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: "" }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.mint[0].field: is empty",
		},
		{
			"a mint endpoint on a port nothing opens",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key, port: 8443 }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.mint[0].port: nothing this service declares opens api.acme.dev:8443",
		},
		{
			"a mint endpoint whose port is explicitly zero",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key, port: 0 }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.mint[0].port: 0 is not a TCP port",
		},
		{
			"an endpoint URL carrying userinfo",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://user@auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.tokenEndpoint: \"https://user@auth.acme.dev/oauth/token\" carries userinfo",
		},
		{
			"a mint endpoint on a port that is not one",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key, port: 70000 }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.mint[0].port: 70000 is not a TCP port",
		},
		{
			"a mint endpoint host the grant does not name",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: keys.acme.dev, path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			`services.acme.oauth.mint[0].host: "keys.acme.dev" is neither an inject domain nor the token endpoint's host`,
		},
		{
			"a poll secret that is also a token field",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token
        pollSecrets: [code_verifier, refresh_token]
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device.pollSecrets[1]: \"refresh_token\" is already a token field",
		},
		{
			"a poll secret named twice",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token
        pollSecrets: [code_verifier, code_verifier]
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device.pollSecrets[1]: \"code_verifier\" is named twice",
		},
		{
			"a poll secret with no name",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      flow: device
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token
        pollSecrets: [""]
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.device.pollSecrets[0]: is empty",
		},
		{
			"a token shape that is not a shape",
			`
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      tokenShape: opaquejwt
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`,
			"services.acme.oauth.tokenShape: \"opaquejwt\" is not a shape",
		},
		{
			"a service name a project could not reference",
			"services:\n  Acme Corp:\n    static:\n      env: ACME_TOKEN\n      inject: [{ domain: api.acme.dev }]\n",
			`"Acme Corp" is not a service name`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := testCatalogDocument(t, tc.body)
			if err == nil {
				t.Fatalf("want an error mentioning %q, got none", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// TestARefusedServiceMayCarryAnEmptyNetworkBlock pins the one place the Go
// validator and the JSON schema could drift on the refused class: the Go type
// cannot tell an absent `network` from an empty one, so the rule both state is
// "a refused service's network.allow is empty", not "it has no network key".
// The schema says so with `maxItems: 0` for exactly this reason.
func TestARefusedServiceMayCarryAnEmptyNetworkBlock(t *testing.T) {
	cat, err := testCatalogDocument(t,
		"services:\n  acme:\n    refused: \"nothing crosses the proxy\"\n    network:\n      allow: []\n")
	if err != nil {
		t.Fatalf("an empty allow under a refused service is not an error: %v", err)
	}
	if got := cat.Services["acme"].Refused; got == "" {
		t.Fatal("the refused entry did not survive the load")
	}
}

// TestCatalogRejectsTwoServicesThatNeedOneGuestVariable: the guest variable
// a sentinel is injected into is derived from the service name, and `-` and
// `_` both become `_`, so two catalog names can reach one variable.
func TestCatalogRejectsTwoServicesThatNeedOneGuestVariable(t *testing.T) {
	const entry = `
      tokenEndpoint: https://console.acme.internal/oauth/token
      inject: [{ domain: api.acme.internal, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`
	_, err := testCatalogDocument(t,
		"services:\n  acme-models:\n    oauth:"+entry+"  acme_models:\n    oauth:"+entry)
	if err == nil {
		t.Fatal("two services needing one guest variable loaded")
	}
	if !strings.Contains(err.Error(), "acme-models") || !strings.Contains(err.Error(), "acme_models") ||
		!strings.Contains(err.Error(), "DISTRIBUTED_INTERNAL_OAUTH_ACCESS_ACME_MODELS") {
		t.Fatalf("error %q does not name both services and the variable", err)
	}
}

// TestSplitGrantIDReadsBothHalves: the broker has one socket for every VM on
// the machine, so the id is the only thing telling it which topic's sentinels
// were asked for. Both halves are checked — an id whose topic half is missing
// or malformed is refused rather than looked up, because the topic half is
// exactly what makes the separator unambiguous.
func TestSplitGrantIDReadsBothHalves(t *testing.T) {
	for _, tc := range []struct {
		id, topic, service string
		ok                 bool
	}{
		{id: "tpc_01HZ/anthropic", topic: "tpc_01HZ", service: "anthropic", ok: true},
		{id: "tpc_01HZ/github-copilot", topic: "tpc_01HZ", service: "github-copilot", ok: true},
		// The service name alone: what the id used to be, and what a runtime
		// configured by an older node would still send.
		{id: "anthropic"},
		{id: ""},
		{id: "/anthropic"},
		{id: "tpc_01HZ/"},
		// The left half reads to the first separator, so a topic that
		// contained one would silently reparse into a different grant. Both
		// spellings are refused.
		{id: "tpc/01HZ/anthropic"},
		{id: "tpc_01HZ/anthropic/extra"},
		{id: "-tpc_01HZ/anthropic"},
		{id: "tpc 01HZ/anthropic"},
		{id: "tpc_01HZ/Anthropic"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			topic, service, ok := SplitGrantID(tc.id)
			if ok != tc.ok || topic != tc.topic || service != tc.service {
				t.Errorf("SplitGrantID(%q) = %q, %q, %v; want %q, %q, %v",
					tc.id, topic, service, ok, tc.topic, tc.service, tc.ok)
			}
		})
	}
	if got := GrantID("tpc_01HZ", "anthropic"); got != "tpc_01HZ/anthropic" {
		t.Errorf("GrantID = %q", got)
	}
}

// TestAServiceNetworkAllowOpensAMintEndpointsPort: the route to a mint endpoint
// may come from the entry's own `network.allow`, and not only from an inject
// domain or an endpoint URL. A selected service's support hosts are composed
// into the topic's egress exactly like the rest, so a validator that ignored
// them would refuse a catalog that works — the failure that matters here is a
// rule stricter than the thing it models, not looser.
func TestAServiceNetworkAllowOpensAMintEndpointsPort(t *testing.T) {
	for _, tc := range []struct{ name, allow string }{
		{"an exact host and port", "api.acme.dev:8443"},
		// A leading-dot suffix opens the domain and everything under it, which
		// is how the firewall reads the same line.
		{"a leading-dot suffix", ".acme.dev:8443"},
		// checkHost accepts a zero-padded port and the runtime parses it, so
		// this line opens 8443 exactly like the first. Comparing the digits
		// rather than the number would make it a different port here and refuse
		// an entry that works.
		{"a zero-padded port", "api.acme.dev:08443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `
services:
  acme:
    network:
      allow: ["` + tc.allow + `"]
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key, port: 8443 }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`
			if _, err := testCatalogDocument(t, body); err != nil {
				t.Fatalf("network.allow opens the port, so the entry is reachable: %v", err)
			}
		})
	}

	// The same entry without that line is what makes the two cases above mean
	// something: the port is otherwise opened by nothing.
	_, err := testCatalogDocument(t, `
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key, port: 8443 }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`)
	if err == nil {
		t.Fatal("precondition: without the network.allow line the port is opened by nothing")
	}
	// And refused for that reason rather than for some other flaw in the body
	// the three cases above share, which would make all of them prove nothing.
	if !strings.Contains(err.Error(), "nothing this service declares opens api.acme.dev:8443") {
		t.Fatalf("precondition: refused for the wrong reason: %v", err)
	}
}

// TestAMintEndpointMayNameTheTokenEndpointsHost: the rule is not "an inject
// domain" but "a host this grant names", and the token endpoint's own host is
// the other half of that. A provider that mints its key
// at the same host it exchanges tokens at is a catalog nobody could write
// otherwise.
func TestAMintEndpointMayNameTheTokenEndpointsHost(t *testing.T) {
	cat, err := testCatalogDocument(t, `
services:
  acme:
    oauth:
      tokenEndpoint: https://auth.acme.dev:8443/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: auth.acme.dev, path: /v1/keys, field: raw_key, port: 8443 }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`)
	if err != nil {
		t.Fatalf("the token endpoint's host is a host the grant names: %v", err)
	}
	mint := cat.Services["acme"].OAuth.Mint
	if len(mint) != 1 {
		t.Fatalf("mint = %+v; want the one endpoint", mint)
	}
	// The port travels: the other endpoints carry theirs in their URL, and a
	// grant whose host is served off 443 and whose mint endpoint said nothing
	// would quietly never match.
	if mint[0].Port == nil || *mint[0].Port != 8443 || mint[0].TCPPort() != 8443 {
		t.Errorf("port = %v; want the one the entry named", mint[0].Port)
	}
}

// TestAPollEndpointMayBeTheTokenEndpoint: the collision rule is about two
// endpoints the runtime would have to choose between, not about one endpoint
// written twice. Most device flows poll the token endpoint, and that pair is
// byte-equal rather than merely equivalent.
func TestAPollEndpointMayBeTheTokenEndpoint(t *testing.T) {
	_, err := testCatalogDocument(t, `
services:
  acme:
    oauth:
      flow: device
      tokenEndpoint: https://auth.acme.dev/oauth/token
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`)
	if err != nil {
		t.Fatalf("a poll endpoint that is the token endpoint is one endpoint, not a collision: %v", err)
	}
}

// TestEndpointsMayShareAPathAndDifferByQuery: the runtime configures itself
// with the whole target and compares one carrying a query byte for byte, never
// by path. Two endpoints on one path that differ by their query are therefore
// two endpoints to it, and refusing them here would be this validation
// inventing a rule the thing it models does not have.
//
// The token and poll pair is the case worth spelling out in both orders: the
// proxy tells a poll from a refresh by the sentinel in the request body rather
// than by the URL, so a query between them separates nothing — and a rule that
// went by resolution order alone would refuse one of the two orderings and not
// the other, which is a rule nobody could have predicted from the code.
func TestEndpointsMayShareAPathAndDifferByQuery(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"a mint endpoint beside a query-carrying token endpoint", `
services:
  acme:
    oauth:
      tokenEndpoint: https://api.acme.dev/v1/keys?tenant=a
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      mint:
        - { host: api.acme.dev, path: /v1/keys, field: raw_key }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`},
		{"a poll endpoint a query separates from the token endpoint", `
services:
  acme:
    oauth:
      flow: device
      tokenEndpoint: https://auth.acme.dev/oauth/token
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token?grant=device
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`},
		{"the same pair with the query on the token endpoint", `
services:
  acme:
    oauth:
      flow: device
      tokenEndpoint: https://auth.acme.dev/oauth/token?grant=refresh
      device:
        codeEndpoint: https://auth.acme.dev/device/code
        pollEndpoint: https://auth.acme.dev/oauth/token
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`},
		{"a device pair separated only by its query", `
services:
  acme:
    oauth:
      flow: device
      tokenEndpoint: https://auth.acme.dev/oauth/token?grant=refresh
      device:
        codeEndpoint: https://auth.acme.dev/oauth/token?grant=code
        pollEndpoint: https://auth.acme.dev/oauth/token?grant=poll
      inject: [{ domain: api.acme.dev, scheme: bearer }]
      fields: { access: access_token, refresh: refresh_token }
      source: { path: ~/.acme/credentials.json, object: oauth, access: access, refresh: refresh }
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := testCatalogDocument(t, tc.body); err != nil {
				t.Fatalf("the runtime keeps these apart, so the catalog must too: %v", err)
			}
		})
	}
}
