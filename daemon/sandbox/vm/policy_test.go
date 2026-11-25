package vm

import (
	"strings"
	"testing"
)

func TestSplitAllow(t *testing.T) {
	tests := []struct {
		entry string
		dest  string
		port  string
	}{
		{entry: "registry.npmjs.org", dest: "registry.npmjs.org", port: "443"},
		{entry: ".docker.io", dest: ".docker.io", port: "443"},
		{entry: "api.staging.acme.dev:8443", dest: "api.staging.acme.dev", port: "8443"},
		{entry: ".acme.dev:80", dest: ".acme.dev", port: "80"},
		{entry: "192.0.2.4", dest: "192.0.2.4", port: "443"},
		{entry: "[2001:db8::4]:8443", dest: "2001:db8::4", port: "8443"},
		{entry: "2001:db8::4", dest: "2001:db8::4", port: "443"},
		// Only digits after the last colon are a port — the same reading the
		// config validator does, so an entry means one thing in both places.
		{entry: "api.acme.dev:v2", dest: "api.acme.dev:v2", port: "443"},
	}
	for _, test := range tests {
		t.Run(test.entry, func(t *testing.T) {
			dest, port := splitAllow(test.entry)
			if dest != test.dest || port != test.port {
				t.Errorf("splitAllow(%q) = %q, %q; want %q, %q", test.entry, dest, port, test.dest, test.port)
			}
		})
	}
}

// TestEgressDestinationRewritesOnlyTheHostAlias: every hostname is its own
// policy entry, and the runtime's host alias is the one that is not — it
// becomes the "host" group, port intact, because a domain rule naming that
// alias matches nothing the runtime ever recorded a binding for.
//
// What the policy then does with every declared destination is asserted in
// `policy_vm_test.go`, beside networkPolicy itself.
func TestEgressDestinationRewritesOnlyTheHostAlias(t *testing.T) {
	tests := []struct{ entry, want string }{
		{entry: "api.stripe.com", want: "api.stripe.com"},
		{entry: "api.stripe.com:8443", want: "api.stripe.com:8443"},
		{entry: ".acme.dev:8443", want: ".acme.dev:8443"},
		{entry: "API.Stripe.COM", want: "api.stripe.com"},
		{entry: RuntimeHostAlias, want: "host"},
		{entry: RuntimeHostAlias + ":8080", want: "host:8080"},
		{entry: strings.ToUpper(RuntimeHostAlias) + ":8080", want: "host:8080"},
		// A hostname the alias is merely a suffix of is somebody else's, and
		// the "host" group is not where its traffic goes.
		{entry: "not." + RuntimeHostAlias, want: "not." + RuntimeHostAlias},
	}
	for _, test := range tests {
		t.Run(test.entry, func(t *testing.T) {
			if got := egressDestination(test.entry); got != test.want {
				t.Errorf("egressDestination(%q) = %q, want %q", test.entry, got, test.want)
			}
		})
	}
}

// The bypass is the allowed destinations a secret cannot travel to, in the
// runtime's own pattern vocabulary. A suffix entry contributes both patterns
// the runtime needs, and each is withheld on its own: a secret bound to one
// subdomain must not intercept the whole tree, and one bound to the tree must
// not leave a subdomain spliced.
func TestTLSBypassWithholdsEveryDestinationASecretCanReach(t *testing.T) {
	claims := func(entries ...string) []interceptClaim {
		var all []interceptClaim
		for _, entry := range entries {
			claim, ok := claimOf(entry)
			if !ok {
				t.Fatalf("%q is not a claim", entry)
			}
			all = append(all, claim)
		}
		return all
	}
	tests := []struct {
		name     string
		declared []string
		claims   []interceptClaim
		want     []string
	}{
		{
			name:     "nothing claimed",
			declared: []string{"registry.npmjs.org", ".docker.io"},
			want:     []string{"*.docker.io", "docker.io", "registry.npmjs.org"},
		},
		{
			name:     "an exact claim withholds its own host alone",
			declared: []string{"registry.npmjs.org", "proxy.golang.org"},
			claims:   claims("registry.npmjs.org"),
			want:     []string{"proxy.golang.org"},
		},
		{
			name:     "a claim inside a suffix keeps the tree intercepted",
			declared: []string{".acme.dev"},
			claims:   claims("api.acme.dev"),
			want:     []string{"acme.dev"},
		},
		{
			// Required, not merely conservative: the runtime reads `*.acme.dev`
			// as matching the bare `acme.dev` too, so emitting it while the
			// bare domain is claimed would splice a connection the secret
			// travels on.
			name:     "an exact claim withholds the tree that would match it",
			declared: []string{".acme.dev"},
			claims:   claims("acme.dev"),
		},
		{
			name:     "a suffix claim covers the bare domain too",
			declared: []string{".acme.dev", "api.acme.dev"},
			claims:   claims("*.acme.dev"),
		},
		{
			name:     "the runtime alias is a name to the proxy like any other",
			declared: []string{RuntimeHostAlias},
			claims:   claims("example.org"),
			want:     []string{RuntimeHostAlias},
		},
		{
			name:     "an address literal carries no SNI and is no pattern",
			declared: []string{"192.0.2.4", "2001:db8::4", "example.org"},
			claims:   claims("api.example.net"),
			want:     []string{"example.org"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := tlsBypass(test.declared, test.claims)
			if strings.Join(got, ",") != strings.Join(test.want, ",") {
				t.Fatalf("bypass = %v, want %v", got, test.want)
			}
		})
	}
}
