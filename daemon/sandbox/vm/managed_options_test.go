//go:build sandboxvm

package vm

import (
	"reflect"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestManagedInitAppliesOnFreshAndRestoredBoot(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, snapshot := range []string{"", "retained-root"} {
			cfg := &sandbox.Config{ResolvedImage: "debian:bookworm", ManagedStorage: &protocol.SandboxStorageCommand{Settings: protocol.SandboxDockerSettings{Enabled: enabled, Capacities: protocol.SandboxStorageCapacities{RootBytes: 8 << 30}}}}
			opts, err := createOptions(cfg, "", snapshot, "", nil, nil, nil, nil, nil, protocol.SandboxLogOff)
			if err != nil {
				t.Fatal(err)
			}
			var runtime microsandbox.SandboxConfig
			for _, option := range opts {
				option(&runtime)
			}
			want := "off"
			if enabled {
				want = "on"
			}
			if runtime.Init == nil || runtime.Init.Cmd != ManagedSandboxInit || !reflect.DeepEqual(runtime.Init.Args, []string{want}) {
				t.Fatalf("enabled=%v snapshot=%s init=%+v", enabled, snapshot, runtime.Init)
			}
			if snapshot == "" && (runtime.RootDisk == nil || runtime.RootDisk.SizeMiB != 8192) {
				t.Fatalf("root config: %+v", runtime.RootDisk)
			}
			if snapshot != "" && runtime.RootDisk != nil {
				t.Fatal("snapshot boot must not implicitly resize retained root")
			}
		}
	}
}

func TestManagedDockerPolicyOffPreservesExplicitGrant(t *testing.T) {
	cfg := &sandbox.Config{ManagedStorage: &protocol.SandboxStorageCommand{Settings: protocol.SandboxDockerSettings{Enabled: true}}}
	cfg.Network.Allow = []string{"registry-1.docker.io:443", "example.org:443"}
	on, _ := networkPolicy(cfg, nil, nil, nil, nil)
	seen := map[string]bool{}
	for _, rule := range on.Rules[1:] {
		if rule.Port != "443" || seen[rule.Destination] {
			t.Fatalf("unexpected or duplicate rule: %+v", rule)
		}
		seen[rule.Destination] = true
	}
	if len(seen) != 6 || !seen["auth.docker.io"] || !seen["example.org"] {
		t.Fatalf("on destinations: %v", seen)
	}
	cfg.ManagedStorage.Settings.Enabled = false
	off, _ := networkPolicy(cfg, nil, nil, nil, nil)
	if len(off.Rules) != 3 || off.Rules[1].Destination != "registry-1.docker.io" || off.Rules[2].Destination != "example.org" {
		t.Fatalf("off removed explicit grant: %+v", off.Rules)
	}
	if off.DefaultEgress != microsandbox.PolicyActionDeny || off.DefaultIngress != microsandbox.PolicyActionDeny {
		t.Fatal("managed policy widened default")
	}
}

// A registry the operator approved the guest to pull from is reachable while
// managed Docker is on, and only then: without a Docker daemon in the guest
// nothing there pulls, and the approval opens no route of its own.
func TestGuestApprovedRegistriesAreReachableWhileDockerIsOn(t *testing.T) {
	cfg := &sandbox.Config{ManagedStorage: &protocol.SandboxStorageCommand{Settings: protocol.SandboxDockerSettings{Enabled: true}}}
	cfg.GuestRegistries = []string{"europe-docker.pkg.dev", "registry.example.com:5000"}
	on, _ := networkPolicy(cfg, nil, nil, nil, nil)
	ports := map[string]string{}
	for _, rule := range on.Rules[1:] {
		ports[rule.Destination] = rule.Port
	}
	if ports["europe-docker.pkg.dev"] != "443" || ports["registry.example.com"] != "5000" {
		t.Fatalf("approved registry rules = %v", ports)
	}
	cfg.ManagedStorage.Settings.Enabled = false
	off, _ := networkPolicy(cfg, nil, nil, nil, nil)
	if len(off.Rules) != 1 {
		t.Fatalf("Docker off opened a registry route anyway: %+v", off.Rules)
	}
}

// bootTLS composes a boot and returns the TLS configuration it hands the
// runtime, which is nil wherever the boot intercepts everything it reaches.
func bootTLS(t *testing.T, cfg *sandbox.Config, clone *CloneSecret, static []*StaticSecret, logLevel protocol.SandboxLogLevel) *microsandbox.TLSConfig {
	t.Helper()
	return bootTLSWithGrants(t, cfg, nil, clone, nil, static, logLevel)
}

// bootTLSWithGrants is bootTLS for the two secret classes a clone and a
// project secret leave out.
func bootTLSWithGrants(t *testing.T, cfg *sandbox.Config, grants []sandbox.OAuthGrant, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret, logLevel protocol.SandboxLogLevel) *microsandbox.TLSConfig {
	t.Helper()
	opts, err := createOptions(cfg, "", "", "", grants, nil, clone, service, static, logLevel)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	if runtime.Network == nil {
		t.Fatal("boot composed no network policy")
	}
	return runtime.Network.TLS
}

// A destination no secret of this topic can travel to is spliced rather than
// terminated, so a client inside the VM with a trust store of its own — a
// Docker build step's container above all — verifies the real server's chain.
// The hosts a secret is registered for stay intercepted, because that is where
// the substitution happens.
func TestBootInterceptsOnlyWhereASecretTravels(t *testing.T) {
	cfg := &sandbox.Config{ResolvedImage: "debian:bookworm"}
	cfg.Network.Allow = []string{"registry.npmjs.org", "proxy.golang.org", ".acme.dev"}
	clone, err := NewCloneSecret("https://github.com/oldco/distributed.git", "clone-token")
	if err != nil {
		t.Fatal(err)
	}
	static, err := NewStaticSecrets("topic", map[string][]string{"ACME_TOKEN": {".acme.dev"}}, map[string]string{"ACME_TOKEN": "value"})
	if err != nil {
		t.Fatal(err)
	}
	tls := bootTLS(t, cfg, clone, static, protocol.SandboxLogInfo)
	if tls == nil {
		t.Fatal("every destination was intercepted")
	}
	if !reflect.DeepEqual(tls.Bypass, []string{"proxy.golang.org", "registry.npmjs.org"}) {
		t.Fatalf("bypass = %v", tls.Bypass)
	}
}

// Every class of secret the boot registers claims its own destinations, or the
// two lists drift: a grant's inject domains, the endpoints of its flow and its
// mint hosts, and the repo-service grant's inject domains are all destinations
// a value is substituted onto, and a boot that opened them and then spliced
// them would send a placeholder to a service that wanted the token.
func TestEveryClassOfSecretClaimsItsOwnDestinations(t *testing.T) {
	cfg := &sandbox.Config{ResolvedImage: "debian:bookworm"}
	cfg.Network.Allow = []string{"registry.npmjs.org"}
	clone, err := NewCloneSecret("https://github.com/oldco/distributed.git", "clone-token")
	if err != nil {
		t.Fatal(err)
	}
	service := clone.ServiceSecret(sandbox.StaticService{
		Env: "GITHUB_TOKEN", Inject: []sandbox.Inject{{Domain: "api.github.com"}},
	})
	grants := []sandbox.OAuthGrant{{Service: "anthropic", OAuth: sandbox.OAuthService{
		Inject:        []sandbox.Inject{{Domain: "api.anthropic.com"}},
		TokenEndpoint: "https://console.anthropic.com/v1/oauth/token",
		Device:        &sandbox.DeviceFlow{CodeEndpoint: "https://device.anthropic.com/code", PollEndpoint: "https://device.anthropic.com/poll"},
		Mint:          []sandbox.MintEndpoint{{Host: "api.anthropic.com", Path: "/mint", Field: "key"}},
	}}}

	tls := bootTLSWithGrants(t, cfg, grants, clone, service, nil, protocol.SandboxLogInfo)
	if tls == nil {
		t.Fatal("every destination was intercepted")
	}
	// The project's own line is the one destination here no secret travels to.
	if !reflect.DeepEqual(tls.Bypass, []string{"registry.npmjs.org"}) {
		t.Fatalf("bypass = %v", tls.Bypass)
	}
}

// Trace is the level that exists to read traffic, and it reads it by
// intercepting it: a spliced connection is recorded nowhere.
func TestTraceInterceptsEverything(t *testing.T) {
	cfg := &sandbox.Config{ResolvedImage: "debian:bookworm"}
	cfg.Network.Allow = []string{"registry.npmjs.org"}
	clone, err := NewCloneSecret("https://github.com/oldco/distributed.git", "clone-token")
	if err != nil {
		t.Fatal(err)
	}
	if tls := bootTLS(t, cfg, clone, nil, protocol.SandboxLogTrace); tls != nil {
		t.Fatalf("trace bypassed %v", tls.Bypass)
	}
}

// A boot that registers no secret intercepts nothing to begin with — the
// runtime turns interception on because a secret was registered — so it is
// handed no bypass list either.
func TestABootWithoutSecretsIsHandedNoTLSConfiguration(t *testing.T) {
	cfg := &sandbox.Config{ResolvedImage: "debian:bookworm"}
	cfg.Network.Allow = []string{"registry.npmjs.org"}
	if tls := bootTLS(t, cfg, nil, nil, protocol.SandboxLogInfo); tls != nil {
		t.Fatalf("interception was configured for a boot with no secret: %v", tls.Bypass)
	}
}
