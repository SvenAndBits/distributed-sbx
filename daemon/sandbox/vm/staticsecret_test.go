//go:build sandboxvm

package vm

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// declared is the project's own secrets as the node composes them: the
// destinations from `secrets.allow`, the values from the operator's sources.
func declared(topic string) []*StaticSecret {
	secrets, err := NewStaticSecrets(topic,
		map[string][]string{
			"STRIPE_KEY": {"api.stripe.com"},
			"ACME_KEY":   {".acme.dev:8443"},
		},
		map[string]string{
			"STRIPE_KEY": "sk_live_the-real-thing",
			"ACME_KEY":   "acme-real",
		})
	if err != nil {
		panic(err)
	}
	return secrets
}

// runtimeConfig runs a boot's options into the config the SDK would send.
func runtimeConfig(t *testing.T) func([]microsandbox.SandboxOption, error) microsandbox.SandboxConfig {
	t.Helper()
	return func(opts []microsandbox.SandboxOption, err error) microsandbox.SandboxConfig {
		if err != nil {
			t.Fatal(err)
		}
		var runtime microsandbox.SandboxConfig
		for _, option := range opts {
			option(&runtime)
		}
		return runtime
	}
}

// TestStaticSecretsAreRegisteredWithTheirDeclaredDestinations: one wire secret
// per declared name, the real value host-side, the per-topic placeholder in the
// guest, and substitution bound to exactly what `secrets.allow` named — an
// exact host as an exact host, a leading-dot suffix as the runtime's wildcard,
// which matches the domain and its subdomains.
func TestStaticSecretsAreRegisteredWithTheirDeclaredDestinations(t *testing.T) {
	runtime := runtimeConfig(t)(createOptions(&sandbox.Config{ResolvedImage: testImage},
		"", "", "", nil, nil, nil, nil, declared("tpc_1"), protocol.SandboxLogOff))

	if len(runtime.Secrets) != 2 {
		t.Fatalf("secrets = %d, want one per declared name", len(runtime.Secrets))
	}
	// Declared-name order, so a boot's options are the same list every time.
	acme, stripe := runtime.Secrets[0], runtime.Secrets[1]
	if acme.EnvVar != "ACME_KEY" || stripe.EnvVar != "STRIPE_KEY" {
		t.Fatalf("env vars = %q, %q, want the declared names in order", acme.EnvVar, stripe.EnvVar)
	}
	if stripe.Value != "sk_live_the-real-thing" {
		t.Errorf("value = %q, want the operator's real value for the runtime to hold host-side", stripe.Value)
	}
	if stripe.Placeholder != StaticPlaceholder("tpc_1", "STRIPE_KEY") {
		t.Errorf("placeholder = %q, want the topic's own for that name", stripe.Placeholder)
	}
	if !slices.Equal(stripe.Allow, []string{"api.stripe.com"}) {
		t.Errorf("allow = %v, want the declared destination alone", stripe.Allow)
	}
	if stripe.RequireTLSIdentity == nil || !*stripe.RequireTLSIdentity {
		t.Errorf("require TLS identity = %v, want explicitly true for a declared destination", stripe.RequireTLSIdentity)
	}
	if !slices.Equal(acme.Allow, []string{"*.acme.dev"}) {
		t.Errorf("allow = %v, want the suffix as the runtime's wildcard", acme.Allow)
	}
}

// TestDeclaringADestinationOpensItsEgress is SBX-09's rule: `secrets.allow` is
// not copied into `network.allow` by hand, and the port the project wrote on
// the destination is the port the rule carries.
func TestDeclaringADestinationOpensItsEgress(t *testing.T) {
	runtime := runtimeConfig(t)(createOptions(&sandbox.Config{ResolvedImage: testImage},
		"", "", "", nil, nil, nil, nil, declared("tpc_1"), protocol.SandboxLogOff))

	if n := repoHostRules(runtime.Network, "api.stripe.com"); n != 1 {
		t.Errorf("api.stripe.com has %d egress rules, want exactly 1 from its declaration", n)
	}
	found := false
	for _, rule := range runtime.Network.Rules {
		if rule.Destination == ".acme.dev" {
			found = true
			if rule.Port != "8443" {
				t.Errorf("the declared suffix's rule allows port %q, want the declared 8443", rule.Port)
			}
		}
	}
	if !found {
		t.Errorf("no egress rule for the declared suffix .acme.dev: %+v", runtime.Network.Rules)
	}
}

// TestStaticSecretsRideASnapshotBoot: they are wire secrets like the others, and
// the runtime holds secrets per sandbox — a snapshot boot that did not
// re-register them would restore a disk full of placeholders answering nothing.
func TestStaticSecretsRideASnapshotBoot(t *testing.T) {
	runtime := runtimeConfig(t)(createOptions(&sandbox.Config{},
		"", "distributed-topic-tpc_01HZ", "", nil, nil, nil, nil, declared("tpc_1"), protocol.SandboxLogOff))

	if len(runtime.Secrets) != 2 {
		t.Fatalf("secrets = %d on a snapshot boot, want the declared secrets re-registered", len(runtime.Secrets))
	}
}

// TestNoDeclaredSecretsRegistersNothing: a project that declares none is the
// boot it always was.
func TestNoDeclaredSecretsRegistersNothing(t *testing.T) {
	none, err := NewStaticSecrets("tpc_1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime := runtimeConfig(t)(createOptions(&sandbox.Config{ResolvedImage: testImage},
		"", "", "", nil, nil, nil, nil, none, protocol.SandboxLogOff))

	if len(runtime.Secrets) != 0 {
		t.Fatalf("secrets = %+v, want none", runtime.Secrets)
	}
}

// TestStaticPlaceholdersAreTopicAndNameBound: the guest-side half. A
// placeholder is stable for one topic and name — which is what lets a terminal
// spawned long after the boot be handed the same one — and is not shared with
// another topic or another name.
func TestStaticPlaceholdersAreTopicAndNameBound(t *testing.T) {
	mine := StaticPlaceholder("tpc_1", "STRIPE_KEY")
	if again := StaticPlaceholder("tpc_1", "STRIPE_KEY"); again != mine {
		t.Errorf("the same topic and name gave %q then %q", mine, again)
	}
	if other := StaticPlaceholder("tpc_2", "STRIPE_KEY"); other == mine {
		t.Error("another topic holds this topic's placeholder")
	}
	if other := StaticPlaceholder("tpc_1", "OTHER_KEY"); other == mine {
		t.Error("another name holds this name's placeholder")
	}

	env := StaticPlaceholders("tpc_1", map[string][]string{"STRIPE_KEY": {"api.stripe.com"}})
	if env["STRIPE_KEY"] != mine {
		t.Errorf("the guest environment holds %q for STRIPE_KEY, want %q", env["STRIPE_KEY"], mine)
	}
}

// TestStaticSecretRedactsItsValue: a %v in a future log line or error must not
// print the operator's credential. Value receiver, so a dereferenced secret is
// covered too.
func TestStaticSecretRedactsItsValue(t *testing.T) {
	secret := declared("tpc_1")[1]
	for _, formatted := range []string{
		fmt.Sprintf("%v", secret),
		fmt.Sprintf("%+v", secret),
		fmt.Sprintf("%#v", secret),
		fmt.Sprintf("%+v", *secret),
	} {
		if strings.Contains(formatted, "sk_live_the-real-thing") {
			t.Errorf("a formatted static secret leaked its value: %s", formatted)
		}
		if !strings.Contains(formatted, "REDACTED") {
			t.Errorf("a formatted static secret does not say it was redacted: %s", formatted)
		}
	}
}

// TestEveryDeclaredNameMintsItsOwnPlaceholder is the property NewStaticSecrets
// refuses a violation of. A collision cannot be constructed here — the
// derivation is a hash and the guard's branch is unreachable by luck rather
// than by design — so what is asserted is the property itself, across the names
// a project plausibly declares.
func TestEveryDeclaredNameMintsItsOwnPlaceholder(t *testing.T) {
	seen := map[string]string{}
	for _, name := range []string{
		"STRIPE_KEY", "ACME_KEY", "OPENAI_API_KEY", "NPM_TOKEN", "SENTRY_DSN",
		"DATABASE_URL", "A", "A_", "_A", "AA",
	} {
		placeholder := StaticPlaceholder("tpc_1", name)
		if other, taken := seen[placeholder]; taken {
			t.Errorf("%s and %s mint the same placeholder %q", other, name, placeholder)
		}
		seen[placeholder] = name
	}
}
