package sandbox

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestRelayLeasesDefaultsAndAddresses(t *testing.T) {
	for _, address := range []string{"", "127.0.0.1", "::1", "0.0.0.0", "::", "10.0.0.5", "2001:db8::1"} {
		t.Run(address, func(t *testing.T) {
			body := "relay:\n  leases:\n    - port: 3000\n      key: web-app\n      address: '" + address + "'\n      env: []\n    - port: 4000\n      key: auth\n      subdomain: login\n      env: [PUBLIC_URL, NEXTAUTH_URL]\n"
			cfg, err := Decode([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.Validate(testCatalog(t)); err != nil {
				t.Fatal(err)
			}
			if got := cfg.Relay.Leases[0]; got.Subdomain != "web-app" || got.Address != address || !slices.Equal(got.Env, []string{"DISTRIBUTED_RELAY_WEB_APP"}) {
				t.Errorf("defaulted lease = %+v", got)
			}
			if got := cfg.Relay.Leases[1]; got.Subdomain != "login" || !slices.Equal(got.Env, []string{"PUBLIC_URL", "NEXTAUTH_URL"}) {
				t.Errorf("explicit lease = %+v", got)
			}
			if err := cfg.Validate(testCatalog(t)); err != nil {
				t.Fatalf("validation of a normalized config: %v", err)
			}
		})
	}
}

func TestRelayLeasesRejectInvalidDeclarations(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"missing port", "    - key: web\n", "relay.leases[0].port"},
		{"port above range", "    - {port: 65536, key: web}\n", "relay.leases[0].port"},
		{"duplicate port", "    - {port: 3000, key: auth}\n    - {port: 3000, key: web}\n", "relay.leases[1].port"},
		{"missing key", "    - {port: 3000}\n", "relay.leases[0].key"},
		{"uppercase key", "    - {port: 3000, key: Web}\n", "relay.leases[0].key"},
		{"long key", "    - {port: 3000, key: " + strings.Repeat("a", 64) + "}\n", "relay.leases[0].key"},
		{"hyphen edge", "    - {port: 3000, key: -web}\n", "relay.leases[0].key"},
		{"duplicate key", "    - {port: 3000, key: web}\n    - {port: 4000, key: web}\n", "relay.leases[1].key"},
		{"invalid subdomain", "    - {port: 3000, key: web, subdomain: APP}\n", "relay.leases[0].subdomain"},
		{"duplicate default subdomain", "    - {port: 3000, key: web, subdomain: auth}\n    - {port: 4000, key: auth}\n", "relay.leases[1].subdomain"},
		{"hostname address", "    - {port: 3000, key: web, address: localhost}\n", "relay.leases[0].address"},
		{"port in address", "    - {port: 3000, key: web, address: '127.0.0.1:3000'}\n", "relay.leases[0].address"},
		{"zoned address", "    - {port: 3000, key: web, address: 'fe80::1%eth0'}\n", "relay.leases[0].address"},
		{"multicast address", "    - {port: 3000, key: web, address: 224.0.0.1}\n", "relay.leases[0].address"},
		{"invalid env", "    - {port: 3000, key: web, env: [BAD-NAME]}\n", "relay.leases[0].env[0]"},
		{"duplicate explicit env", "    - {port: 3000, key: web, env: [URL, URL]}\n", "relay.leases[0].env[1]"},
		{"duplicate across leases", "    - {port: 3000, key: web, env: [PUBLIC_URL]}\n    - {port: 4000, key: auth, env: [PUBLIC_URL]}\n", "relay.leases[1].env[0]"},
		{"generated explicit collision", "    - {port: 3000, key: web}\n    - {port: 4000, key: auth, env: [DISTRIBUTED_RELAY_WEB]}\n", "relay.leases[1].env[0]"},
		{"explicit generated collision", "    - {port: 3000, key: auth, env: [DISTRIBUTED_RELAY_WEB]}\n    - {port: 4000, key: web}\n", "relay.leases[0].env[0]"},
		{"unknown lease field", "    - {port: 3000, key: web, other: value}\n", "field other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte("relay:\n  leases:\n"+tc.body), testCatalog(t))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRelayLeasesEnvironmentCollisions(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"vars", "env:\n  vars: {PUBLIC_URL: existing}\nrelay:\n  leases:\n    - {port: 3000, key: web, env: [PUBLIC_URL]}\n", "also in env.vars"},
		{"generated vars", "env:\n  vars: {DISTRIBUTED_RELAY_WEB: existing}\nrelay:\n  leases:\n    - {port: 3000, key: web}\n", "also in env.vars"},
		{"secret", "secrets:\n  allow: {PUBLIC_URL: [example.com]}\nrelay:\n  leases:\n    - {port: 3000, key: web, env: [PUBLIC_URL]}\n", "also in secrets.allow"},
		{"generated secret", "secrets:\n  allow: {DISTRIBUTED_RELAY_WEB: [example.com]}\nrelay:\n  leases:\n    - {port: 3000, key: web}\n", "also in secrets.allow"},
		{"minted secret", "integrations:\n  secrets:\n    - name: PUBLIC_URL\n      gcp: {serviceAccount: reader@sample-project.iam.gserviceaccount.com}\nsecrets:\n  allow: {PUBLIC_URL: [example.com]}\nrelay:\n  leases:\n    - {port: 3000, key: web, env: [PUBLIC_URL]}\n", "minted secret name"},
		{"catalog secret", "secrets:\n  services: [sentry]\n  sources: [.env.secret]\nrelay:\n  leases:\n    - {port: 3000, key: web, env: [SENTRY_AUTH_TOKEN]}\n", "also in secrets.allow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.body), testCatalog(t))
			if err == nil || !strings.Contains(err.Error(), "relay.leases[0].env[0]") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want relay env path and %q", err, tc.want)
			}
		})
	}
	for _, name := range []string{"DISTRIBUTED_ENDPOINT", "DISTRIBUTED_TOKEN", "DISTRIBUTED_VAULT_TOKEN", "TERM", "COLORTERM", "GH_TOKEN", "SSH_AUTH_SOCK", "DISTRIBUTED_FUTURE", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "BROWSER", "GH_BROWSER", "npm_config_browser"} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte("relay:\n  leases:\n    - {port: 3000, key: web, env: ["+name+"]}\n"), testCatalog(t))
			if err == nil || !strings.Contains(err.Error(), "relay.leases[0].env[0]") || !strings.Contains(err.Error(), "reserved") {
				t.Fatalf("error = %v, want reserved relay env error", err)
			}
		})
	}
}

func TestRelayLeaseSchema(t *testing.T) {
	root := loadSchema(t, "sandbox.schema.json")
	properties := root["properties"].(map[string]any)
	relay := properties["relay"].(map[string]any)
	leases := relay["properties"].(map[string]any)["leases"].(map[string]any)
	item := leases["items"].(map[string]any)
	if item["additionalProperties"] != false || !slices.Equal(item["required"].([]any), []any{"port", "key"}) {
		t.Fatalf("lease schema must require port and key and reject unknown keys: %v", item)
	}
	fields := item["properties"].(map[string]any)
	label := root["$defs"].(map[string]any)["relayLabel"].(map[string]any)
	pattern := regexp.MustCompile(label["pattern"].(string))
	for _, field := range []string{"key", "subdomain"} {
		if fields[field].(map[string]any)["$ref"] != "#/$defs/relayLabel" {
			t.Errorf("%s must use the common DNS-label rule", field)
		}
	}
	for _, name := range []string{"web", "a", strings.Repeat("x", 63), "app-1"} {
		if !pattern.MatchString(name) || !relayLabel.MatchString(name) {
			t.Errorf("%q must pass both label checks", name)
		}
	}
	for _, name := range []string{"", "Web", "-app", "app-", strings.Repeat("x", 64), "a_b"} {
		if pattern.MatchString(name) || relayLabel.MatchString(name) {
			t.Errorf("%q must fail both label checks", name)
		}
	}
	port := fields["port"].(map[string]any)
	if port["type"] != "integer" || port["minimum"] != float64(1) || port["maximum"] != float64(65535) {
		t.Errorf("port schema = %v", port)
	}
}
