//go:build sandboxvm

// What networkPolicy makes of every declared destination. Behind the runtime
// tags because networkPolicy is: manager.go carries them, and a test of it
// cannot be untagged however little of the runtime it touches.
package vm

import (
	"slices"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// repoHostRules counts the egress rules a policy carries for one destination,
// so a composition test can say "exactly once" rather than "somewhere".
func repoHostRules(net *microsandbox.NetworkConfig, destination string) int {
	count := 0
	for _, rule := range net.Rules {
		if rule.Destination == destination {
			count++
		}
	}
	return count
}

// TestEveryDeclaredHostAliasDestinationOpensTheHostGroup is the asymmetry the
// shared rewrite closes, at the level an operator meets it. A destination
// naming the runtime's host alias became a firewall rule naming the alias —
// which never fires — unless it happened to be the clone's, the one path that
// shaped its own entry. Declaring a destination has to open the route from
// every source, or the rule has exceptions nobody can see: an operator's
// `network.allow` line, a grant's inject domain and its token endpoint, and a
// project's own `secrets.allow` destination are all asserted here beside it.
func TestEveryDeclaredHostAliasDestinationOpensTheHostGroup(t *testing.T) {
	secrets, err := NewStaticSecrets("tpc_1",
		map[string][]string{"PROBE_KEY": {RuntimeHostAlias + ":8080"}},
		map[string]string{"PROBE_KEY": "the-real-value"})
	if err != nil {
		t.Fatalf("NewStaticSecrets: %v", err)
	}
	clone, err := NewCloneSecret("http://"+RuntimeHostAlias+":8081/topic.git", "the-pat")
	if err != nil {
		t.Fatalf("NewCloneSecret: %v", err)
	}
	grants := []sandbox.OAuthGrant{{OAuth: sandbox.OAuthService{
		Inject:        []sandbox.Inject{{Domain: RuntimeHostAlias}},
		TokenEndpoint: "https://" + RuntimeHostAlias + ":8082/oauth/token",
	}}}
	cfg := &sandbox.Config{Network: sandbox.Network{Allow: []string{RuntimeHostAlias + ":8083"}}}

	policy, _ := networkPolicy(cfg, grants, clone, nil, secrets)
	if n := repoHostRules(policy, RuntimeHostAlias); n != 0 {
		t.Errorf("the policy names the alias in %d rules, and such a rule can never match: %+v", n, policy.Rules)
	}
	// Past the first rule, which is the runtime's own DNS allow — itself on the
	// host group, at 53, and not one of the declared destinations. Asserted
	// rather than assumed, or a `host` rule that landed at index 0 would be
	// skipped and the port it opened would go unnoticed.
	if dns := microsandbox.Rule.AllowDNS(); policy.Rules[0].Destination != dns.Destination || policy.Rules[0].Port != dns.Port {
		t.Fatalf("the first rule is %+v, want the DNS allow %+v", policy.Rules[0], dns)
	}
	var ports []string
	for _, rule := range policy.Rules[1:] {
		if rule.Destination == "host" {
			ports = append(ports, rule.Port)
		}
	}
	slices.Sort(ports)
	// 443 is the inject domain, which names no port and so means HTTPS.
	if want := []string{"443", "8080", "8081", "8082", "8083"}; !slices.Equal(ports, want) {
		t.Errorf("the host group is open on %v, want %v — one per declared destination", ports, want)
	}

	// Substitution is untouched by the rewrite: it matches the alias by name,
	// which is the whole reason the alias stays legal where it is declared.
	if !slices.Contains(secrets[0].allow, RuntimeHostAlias) {
		t.Errorf("substitution hosts = %v, want the alias by name", secrets[0].allow)
	}
	if clone.host != RuntimeHostAlias {
		t.Errorf("the clone substitutes toward %q, want the alias by name", clone.host)
	}
}

// TestOneDestinationIsOneRuleWhicheverWayItIsSpelled: hostnames are
// case-insensitive, so two spellings of one destination are one rule — the
// collapse networkPolicy promises, which a case-sensitive key would miss.
func TestOneDestinationIsOneRuleWhicheverWayItIsSpelled(t *testing.T) {
	cfg := &sandbox.Config{Network: sandbox.Network{Allow: []string{"API.Stripe.COM", "api.stripe.com"}}}

	policy, _ := networkPolicy(cfg, nil, nil, nil, nil)
	if n := repoHostRules(policy, "api.stripe.com"); n != 1 {
		t.Errorf("api.stripe.com has %d egress rules, want exactly 1: %+v", n, policy.Rules)
	}
}

// TestAClaudeCodeTopicOpensAnthropicWithoutAskingForIt is the Mac incident at
// the firewall. A project image that declares its harness and says nothing at all
// about secrets used to reach here with no grant, and every request the guest
// made to Anthropic was denied until the operator allowed the host by hand.
//
// Selecting a harness selects its logins, so the grant is composed from the
// shipped catalog and this is what the firewall then makes of it: the inject
// domain the harness calls, and the token endpoint's host, which is opened for
// being the token endpoint and has no `network.allow` line of its own
// anywhere. The catalog's support host rides in on cfg.Network.Allow, exactly
// as composeGrants puts it there.
func TestAClaudeCodeTopicOpensAnthropicWithoutAskingForIt(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("default catalog: %v", err)
	}
	cfg, err := sandbox.Parse([]byte("image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"), catalog)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !slices.Equal(cfg.Secrets.Services, []string{"anthropic"}) {
		t.Fatalf("the topic's services = %v, want the claude-code harness's own login", cfg.Secrets.Services)
	}

	// What composeGrants makes of that selection: the catalog entry's support
	// hosts onto the allowlist, and one grant carrying the entry.
	service := catalog.Services["anthropic"]
	cfg.Network.Allow = append(cfg.Network.Allow, service.Network.Allow...)
	grants := []sandbox.OAuthGrant{{Service: "anthropic", OAuth: *service.OAuth}}

	policy, _ := networkPolicy(cfg, grants, nil, nil, nil)
	for _, want := range []string{"api.anthropic.com", "platform.claude.com", "downloads.claude.ai"} {
		if n := repoHostRules(policy, want); n != 1 {
			t.Errorf("%s has %d egress rules, want exactly 1: %+v", want, n, policy.Rules)
		}
	}
	// The token endpoint's host is opened for being the token endpoint. If the
	// catalog ever gives it an allow line of its own this assertion is what
	// says so, rather than the host silently having two reasons to be open.
	if slices.Contains(service.Network.Allow, "platform.claude.com") {
		t.Error("the anthropic entry now allows its own token endpoint host; this test no longer proves the endpoint opens it")
	}
}

// TestTheAllowlistMatchesHostnamesBySNI holds the boot's policy to strict
// hostname mode off: an allowed host whose HTTPS is not intercepted is
// matched by its SNI, not refused for want of an inspectable authority.
func TestTheAllowlistMatchesHostnamesBySNI(t *testing.T) {
	policy, _ := networkPolicy(&sandbox.Config{Network: sandbox.Network{Allow: []string{"example.com"}}}, nil, nil, nil, nil)
	if !policy.DisableStrict {
		t.Error("the boot's policy keeps strict hostname mode on")
	}
}
