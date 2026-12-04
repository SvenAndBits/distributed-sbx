//go:build sandboxvm

// What the config becomes before a VM ever boots, and the one place the
// untagged half of this package says something about the SDK without being able
// to name it. No VM is booted here; the tag is only there because the SDK is.
package vm

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// testImage is the image these options are built for: any reference will do,
// since nothing here pulls or boots it.
const testImage = "alpine:3.19"

func TestHostAliasIPv4PortsOnEveryBoot(t *testing.T) {
	static, err := NewStaticSecrets("topic", map[string][]string{"KEY": {RuntimeHostAlias + ":8080"}}, map[string]string{"KEY": "secret"})
	if err != nil {
		t.Fatal(err)
	}
	clone, err := NewCloneSecret("http://"+RuntimeHostAlias+":8081/topic.git", "credential")
	if err != nil {
		t.Fatal(err)
	}
	service := clone.ServiceSecret(sandbox.StaticService{Env: "TOKEN", Inject: []sandbox.Inject{{Domain: RuntimeHostAlias + ":8086"}}})
	grants := []sandbox.OAuthGrant{{OAuth: sandbox.OAuthService{
		Inject: []sandbox.Inject{{Domain: RuntimeHostAlias}}, TokenEndpoint: "https://" + RuntimeHostAlias + ":8082/token",
	}}}
	cfg := &sandbox.Config{ResolvedImage: testImage, Network: sandbox.Network{Allow: []string{
		RuntimeHostAlias + ":8083", strings.ToUpper(RuntimeHostAlias) + ":8083", "external.example:8085",
	}}}
	for _, tc := range []struct {
		name, snapshot string
		ports          []uint16
	}{
		{name: "image", ports: []uint16{443, 8080, 8081, 8082, 8083, 8086}},
		{name: "snapshot", snapshot: "topic-snapshot", ports: []uint16{443, 8080, 8081, 8082, 8083, 8086}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := createOptions(cfg, "", tc.snapshot, "", grants, nil, clone, service, static, protocol.SandboxLogOff)
			if err != nil {
				t.Fatal(err)
			}
			var runtime microsandbox.SandboxConfig
			for _, option := range opts {
				option(&runtime)
			}
			if runtime.Network == nil {
				t.Fatal("boot has no network")
			}
			ports := slices.Clone(runtime.Network.HostAliasIPv4Ports)
			slices.Sort(ports)
			if !slices.Equal(ports, tc.ports) {
				t.Fatalf("IPv4 host-alias ports = %v, want %v", ports, tc.ports)
			}
			policy, _ := networkPolicy(cfg, grants, clone, service, static)
			if !reflect.DeepEqual(runtime.Network.Rules, policy.Rules) || runtime.Network.DefaultEgress != policy.DefaultEgress || runtime.Network.DefaultIngress != policy.DefaultIngress {
				t.Fatalf("host listener mapping changed authorization: %+v", runtime.Network)
			}
		})
	}
}

func TestHostAliasIPv4PortsRejectInvalidPort(t *testing.T) {
	for _, port := range []string{"0", "65536"} {
		t.Run(port, func(t *testing.T) {
			cfg := &sandbox.Config{ResolvedImage: testImage, Network: sandbox.Network{Allow: []string{RuntimeHostAlias + ":" + port}}}
			opts, err := createOptions(cfg, "", "", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff)
			if err == nil || opts != nil || !strings.Contains(err.Error(), "host-alias TCP port must be between 1 and 65535") {
				t.Fatalf("invalid port produced options %v, error %v", opts, err)
			}
		})
	}
}

func TestHostAliasIPv4PortsDoNotMapDNSOrExternalHosts(t *testing.T) {
	cfg := &sandbox.Config{ResolvedImage: testImage, Network: sandbox.Network{Allow: []string{"external.example:8080"}}}
	opts, err := createOptions(cfg, "", "", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	if runtime.Network == nil || len(runtime.Network.Rules) != 2 {
		t.Fatalf("expected DNS and external-host rules, got %+v", runtime.Network)
	}
	if len(runtime.Network.HostAliasIPv4Ports) != 0 {
		t.Fatalf("unexpected host-alias mappings: %v", runtime.Network.HostAliasIPv4Ports)
	}
}

// Every boot registers placeholder passthrough separately from credential
// substitution. Snapshot boots must keep the policy for placeholders on disk.
func TestManagedPlaceholdersPassThroughOnEveryBoot(t *testing.T) {
	clone, err := NewCloneSecret("https://github.com/acme/topic.git", "clone-credential")
	if err != nil {
		t.Fatal(err)
	}
	service := clone.ServiceSecret(repoServiceEntry(t))
	static, err := NewStaticSecrets("topic", map[string][]string{"NPM_TOKEN": {"registry.npmjs.org"}}, map[string]string{"NPM_TOKEN": "npm-credential"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		snapshot string
	}{
		{name: "image"},
		{name: "snapshot", snapshot: "topic-snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", tc.snapshot, "", nil, nil, clone, service, static, protocol.SandboxLogOff)
			if err != nil {
				t.Fatal(err)
			}
			var runtime microsandbox.SandboxConfig
			for _, option := range opts {
				option(&runtime)
			}
			wantHosts := [][]string{{clone.host}, service.hosts, static[0].allow}
			if len(runtime.Secrets) != len(wantHosts) {
				t.Fatalf("registered %d secrets, want %d", len(runtime.Secrets), len(wantHosts))
			}
			for i, secret := range runtime.Secrets {
				if !slices.Equal(secret.Passthrough, []string{"*"}) {
					t.Errorf("%s passthrough = %v, want any destination", secret.EnvVar, secret.Passthrough)
				}
				if !slices.Equal(secret.Allow, wantHosts[i]) {
					t.Errorf("%s credential destinations = %v, want %v", secret.EnvVar, secret.Allow, wantHosts[i])
				}
				if secret.RequireTLSIdentity == nil || !*secret.RequireTLSIdentity {
					t.Errorf("%s no longer requires verified TLS for credential substitution", secret.EnvVar)
				}
			}
		})
	}
}

// TestStatusLiteralsAreTheSDKs guards the string literals stateOfStatus matches
// on. Without this the untagged state test asserts the literals against
// themselves and would stay green through a rename that made every topic's
// state an error.
func TestStatusLiteralsAreTheSDKs(t *testing.T) {
	for _, status := range []microsandbox.SandboxStatus{
		microsandbox.SandboxStatusRunning,
		microsandbox.SandboxStatusDraining,
		microsandbox.SandboxStatusStopped,
		microsandbox.SandboxStatusCrashed,
		microsandbox.SandboxStatusPaused,
	} {
		if _, err := stateOfStatus(string(status)); err != nil {
			t.Errorf("the SDK has a status this package does not map: %v", err)
		}
	}
}

func TestNetworkPolicyIsDenyByDefault(t *testing.T) {
	cfg := &sandbox.Config{}
	cfg.Network.Allow = []string{"registry.npmjs.org", ".docker.io", "api.acme.dev:8443"}

	policy, _ := networkPolicy(cfg, nil, nil, nil, nil)

	if policy.DefaultEgress != microsandbox.PolicyActionDeny {
		t.Errorf("default egress = %q, want deny", policy.DefaultEgress)
	}
	if policy.DefaultIngress != microsandbox.PolicyActionDeny {
		t.Errorf("default ingress = %q, want deny", policy.DefaultIngress)
	}

	// First match wins, so DNS being first is what makes any of the allowed
	// hostnames resolvable at all.
	if len(policy.Rules) != 1+len(cfg.Network.Allow) {
		t.Fatalf("policy has %d rules, want %d", len(policy.Rules), 1+len(cfg.Network.Allow))
	}
	if got, want := policy.Rules[0], microsandbox.Rule.AllowDNS(); got.Action != want.Action || got.Port != want.Port {
		t.Errorf("the first rule is %+v, want DNS %+v", got, want)
	}

	want := []struct {
		destination string
		port        string
	}{
		{destination: "registry.npmjs.org", port: "443"},
		{destination: ".docker.io", port: "443"},
		{destination: "api.acme.dev", port: "8443"},
	}
	for i, want := range want {
		rule := policy.Rules[i+1]
		if rule.Action != microsandbox.PolicyActionAllow {
			t.Errorf("rule %d action = %q, want allow", i, rule.Action)
		}
		if rule.Direction != microsandbox.PolicyDirectionEgress {
			t.Errorf("rule %d direction = %q, want egress", i, rule.Direction)
		}
		if rule.Destination != want.destination || rule.Port != want.port {
			t.Errorf("rule %d = %q:%q, want %q:%q", i, rule.Destination, rule.Port, want.destination, want.port)
		}
		if len(rule.Protocols) != 1 || rule.Protocols[0] != microsandbox.PolicyProtocolTCP {
			t.Errorf("rule %d protocols = %v, want [tcp]", i, rule.Protocols)
		}
	}
}

// TestClaudeDesktopHostsComposeWithTheClaudeLogin: a topic with the Claude
// Desktop switch on that also declares claude-code opens each host once, and
// the login's grant still claims its hosts for substitution, so none of them
// is spliced past the proxy.
func TestClaudeDesktopHostsComposeWithTheClaudeLogin(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := catalog.ClaudeDesktopHosts()
	if err != nil {
		t.Fatal(err)
	}
	anthropic := catalog.Services["anthropic"]
	cfg := &sandbox.Config{}
	// The order the node composes them in: the switch's hosts, then the
	// login's support hosts.
	cfg.Network.Allow = append(slices.Clone(hosts), anthropic.Network.Allow...)
	grants := []sandbox.OAuthGrant{{OAuth: *anthropic.OAuth}}

	policy, declared := networkPolicy(cfg, grants, nil, nil, nil)

	seen := map[string]int{}
	for _, rule := range policy.Rules[1:] {
		seen[rule.Destination+":"+rule.Port]++
	}
	for _, host := range hosts {
		if seen[host+":443"] != 1 {
			t.Errorf("%s has %d allow rules, want one: %v", host, seen[host+":443"], seen)
		}
	}
	claims := interceptClaims(grants, nil, nil, nil)
	if bypass := tlsBypass(declared, claims); slices.Contains(bypass, "api.anthropic.com") || slices.Contains(bypass, "platform.claude.com") {
		t.Errorf("bypass %v splices a host the Claude login substitutes toward", bypass)
	}
}

// TestClaudeDesktopHostsAloneAreOrdinaryEgress: without the Claude login the
// switch's hosts are allowed and nothing claims them, so they carry no
// substitution.
func TestClaudeDesktopHostsAloneAreOrdinaryEgress(t *testing.T) {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := catalog.ClaudeDesktopHosts()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &sandbox.Config{}
	cfg.Network.Allow = hosts
	policy, _ := networkPolicy(cfg, nil, nil, nil, nil)
	if len(policy.Rules) != 1+len(hosts) {
		t.Fatalf("policy has %d rules, want DNS and %d hosts", len(policy.Rules), len(hosts))
	}
	if claims := interceptClaims(nil, nil, nil, nil); len(claims) != 0 {
		t.Errorf("claims = %v, want none without a grant", claims)
	}
}

func TestNetworkPolicyWithNoAllowlistReachesNothing(t *testing.T) {
	policy, _ := networkPolicy(&sandbox.Config{}, nil, nil, nil, nil)

	if len(policy.Rules) != 1 {
		t.Fatalf("policy has %d rules, want the DNS one alone", len(policy.Rules))
	}
	if policy.DefaultEgress != microsandbox.PolicyActionDeny {
		t.Errorf("default egress = %q, want deny", policy.DefaultEgress)
	}
}

func TestCreateOptionsNeedAnImageOrASnapshot(t *testing.T) {
	if _, err := createOptions(&sandbox.Config{}, "", "", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err == nil {
		t.Fatal("a config with no image produced options, want an error")
	}
	// From a snapshot the rootfs is already decided, so no image is needed.
	if _, err := createOptions(&sandbox.Config{}, "", "distributed-topic-tpc_01HZ", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
		t.Fatalf("options from a snapshot: %v", err)
	}
}

func TestCreateOptionsRefuseASizeAVMCannotHave(t *testing.T) {
	// Validated configs are only checked for being positive, and the runtime's
	// own fields are a uint8 and a uint32 — silently wrapping is the failure
	// this refuses.
	cpus := 4000
	if _, err := createOptions(&sandbox.Config{ResolvedImage: testImage, CPUs: &cpus}, "", "", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err == nil {
		t.Errorf("cpus = %d produced options, want an error", cpus)
	}
	memory := 1 << 33
	if _, err := createOptions(&sandbox.Config{ResolvedImage: testImage, Memory: &memory}, "", "", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err == nil {
		t.Errorf("memory = %d MiB produced options, want an error", memory)
	}
}

func TestCreateOptionsApplyLogging(t *testing.T) {
	for _, tc := range []struct {
		name      string
		give      protocol.SandboxLogLevel
		want      microsandbox.LogLevel
		wantQuiet bool
	}{
		{name: "off", give: protocol.SandboxLogOff, want: microsandbox.LogLevelDefault, wantQuiet: true},
		{name: "error", give: protocol.SandboxLogError, want: microsandbox.LogLevelError},
		{name: "warn", give: protocol.SandboxLogWarn, want: microsandbox.LogLevelWarn},
		{name: "info", give: protocol.SandboxLogInfo, want: microsandbox.LogLevelInfo},
		{name: "debug", give: protocol.SandboxLogDebug, want: microsandbox.LogLevelDebug},
		{name: "trace", give: protocol.SandboxLogTrace, want: microsandbox.LogLevelTrace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := createOptions(
				&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, nil, nil, nil, tc.give,
			)
			if err != nil {
				t.Fatal(err)
			}
			var runtime microsandbox.SandboxConfig
			for _, option := range opts {
				option(&runtime)
			}
			if runtime.LogLevel != tc.want {
				t.Fatalf("log level = %q, want %q", runtime.LogLevel, tc.want)
			}
			if runtime.QuietLogs != tc.wantQuiet {
				t.Fatalf("quiet logs = %t, want %t", runtime.QuietLogs, tc.wantQuiet)
			}
		})
	}
}

// TestRegistryAuthPullsTheImageAlways: a release-selected default image carries
// the hub's credential and an always-pull policy, so revoked access and image
// updates take effect on the next image-based creation even when cached.
func TestRegistryAuthPullsTheImageAlways(t *testing.T) {
	auth := &RegistryAuth{Username: "docker-user", Password: "dckr_pat_pull"}
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, auth, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	if runtime.RegistryAuth == nil ||
		runtime.RegistryAuth.Username != "docker-user" || runtime.RegistryAuth.Password != "dckr_pat_pull" {
		t.Fatalf("registry auth = %+v, want the credential handed in", runtime.RegistryAuth)
	}
	if runtime.PullPolicy != microsandbox.PullPolicyAlways {
		t.Fatalf("pull policy = %q, want always", runtime.PullPolicy)
	}
}

// TestAnExplicitImageGetsNoRegistryOptions: with no credential handed in — an
// explicit project image — the runtime config carries neither registry auth nor
// a pull policy override.
func TestAnExplicitImageGetsNoRegistryOptions(t *testing.T) {
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	if runtime.RegistryAuth != nil {
		t.Fatalf("registry auth = %+v, want none for an explicit image", runtime.RegistryAuth)
	}
	if runtime.PullPolicy != microsandbox.PullPolicyDefault {
		t.Fatalf("pull policy = %q, want the default", runtime.PullPolicy)
	}
}

// TestASnapshotGetsNoRegistryOptions: snapshot restore continues from disk and
// pulls nothing, so even a credential handed in reaches no runtime option.
func TestASnapshotGetsNoRegistryOptions(t *testing.T) {
	auth := &RegistryAuth{Username: "docker-user", Password: "dckr_pat_pull"}
	opts, err := createOptions(&sandbox.Config{}, "", "distributed-topic-tpc_01HZ", "", nil, auth, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	if runtime.RegistryAuth != nil {
		t.Fatalf("registry auth = %+v, want none from a snapshot", runtime.RegistryAuth)
	}
	if runtime.PullPolicy != microsandbox.PullPolicyDefault {
		t.Fatalf("pull policy = %q, want the default", runtime.PullPolicy)
	}
	// The snapshot pins the image and the root disk, so neither is passed.
	if runtime.FromSnapshot != "distributed-topic-tpc_01HZ" || runtime.FromSnapshotReferenceKind != "" {
		t.Errorf("snapshot = %q (%q), want the topic's snapshot by name", runtime.FromSnapshot, runtime.FromSnapshotReferenceKind)
	}
	if runtime.Image != "" || runtime.RootDisk != nil {
		t.Errorf("image = %q, root disk = %+v, want neither on a snapshot boot", runtime.Image, runtime.RootDisk)
	}
}

// TestCloneSecretIsRegisteredForAnImageBoot: an image-based create with a clone
// secret hands the runtime one wire-substituted secret — the real PAT, the
// per-topic placeholder, the repo host as the only substitution target — and
// the egress its substitution needs, without the host appearing in
// network.allow.
func TestCloneSecretIsRegisteredForAnImageBoot(t *testing.T) {
	secret, err := NewCloneSecret("https://github.com/acme/topic.git", "the-real-pat")
	if err != nil {
		t.Fatal(err)
	}
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, secret, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}

	if len(runtime.Secrets) != 1 {
		t.Fatalf("secrets = %d, want the clone secret alone", len(runtime.Secrets))
	}
	got := runtime.Secrets[0]
	if got.EnvVar != tokenVar {
		t.Errorf("env var = %q, want %q — the one the credential helper reads", got.EnvVar, tokenVar)
	}
	if got.Value != "the-real-pat" {
		t.Errorf("value = %q, want the real PAT for the runtime to hold host-side", got.Value)
	}
	if got.Placeholder != secret.Placeholder() {
		t.Errorf("placeholder = %q, want the secret's own %q", got.Placeholder, secret.Placeholder())
	}
	if len(got.Allow) != 1 || got.Allow[0] != "github.com" {
		t.Errorf("allow = %v, want the repo host alone", got.Allow)
	}
	if got.RequireTLSIdentity == nil || !*got.RequireTLSIdentity {
		t.Errorf("require TLS = %v, want explicitly true for an https repository", got.RequireTLSIdentity)
	}

	// The system bootstrap egress, granted by the secret's declaration and by
	// nothing else — exactly once.
	if n := repoHostRules(runtime.Network, "github.com"); n != 1 {
		t.Errorf("the repo host has %d egress rules, want exactly 1", n)
	}
}

// TestAnHTTPCloneSecretSubstitutesWithoutTLS: the substitution requirement
// mirrors the repository URL's own scheme — the loopback http fixture gets a
// secret that substitutes on plain HTTP, and the egress rule keeps the URL's
// port.
func TestAnHTTPCloneSecretSubstitutesWithoutTLS(t *testing.T) {
	secret, err := NewCloneSecret("http://10.0.0.5:8080/topic.git", "the-real-pat")
	if err != nil {
		t.Fatal(err)
	}
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, secret, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}

	if len(runtime.Secrets) != 1 {
		t.Fatalf("secrets = %d, want the clone secret alone", len(runtime.Secrets))
	}
	got := runtime.Secrets[0]
	if got.RequireTLSIdentity == nil || *got.RequireTLSIdentity {
		t.Errorf("require TLS = %v, want explicitly false for an http repository", got.RequireTLSIdentity)
	}
	if len(got.Allow) != 1 || got.Allow[0] != "10.0.0.5" {
		t.Errorf("allow = %v, want the bare host the proxy matches on", got.Allow)
	}
	if n := repoHostRules(runtime.Network, "10.0.0.5"); n != 1 {
		t.Errorf("the repo host has %d egress rules, want exactly 1", n)
	}
	for _, rule := range runtime.Network.Rules {
		if rule.Destination == "10.0.0.5" && rule.Port != "8080" {
			t.Errorf("the repo host's egress rule allows port %q, want the URL's 8080", rule.Port)
		}
	}
}

// TestNoCloneSecretRegistersNoSecrets: a create with no clone secret — every
// path but preparation — hands the runtime no secrets at all.
func TestNoCloneSecretRegistersNoSecrets(t *testing.T) {
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	if len(runtime.Secrets) != 0 {
		t.Fatalf("secrets = %+v, want none without a clone secret", runtime.Secrets)
	}
}

// repoServiceEntry is the shipped catalog's github entry — the single source
// of the grant's env name and inject domains, read rather than restated so a
// catalog edit cannot drift from what these tests prove.
func repoServiceEntry(t *testing.T) sandbox.StaticService {
	t.Helper()
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("loading the shipped catalog: %v", err)
	}
	svc := catalog.Services[sandbox.RepoService].Static
	if svc == nil {
		t.Fatalf("the shipped catalog has no static %s entry", sandbox.RepoService)
	}
	return *svc
}

// TestRepoServiceGrantRegistersASecondSecret: the explicit github grant hands
// the runtime a second wire-substituted secret — the same PAT behind the fixed
// GITHUB_TOKEN placeholder, allowed toward the catalog entry's inject domains
// — and each inject domain's egress exactly once, even where the repo host is
// one of them.
func TestRepoServiceGrantRegistersASecondSecret(t *testing.T) {
	svc := repoServiceEntry(t)
	secret, err := NewCloneSecret("https://github.com/acme/topic.git", "the-real-pat")
	if err != nil {
		t.Fatal(err)
	}
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", nil, nil, secret, secret.ServiceSecret(svc), nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}

	if len(runtime.Secrets) != 2 {
		t.Fatalf("secrets = %d, want the clone secret and the grant", len(runtime.Secrets))
	}
	got := runtime.Secrets[1]
	if got.EnvVar != svc.Env {
		t.Errorf("env var = %q, want the catalog entry's %q", got.EnvVar, svc.Env)
	}
	if got.Value != "the-real-pat" {
		t.Errorf("value = %q, want the same PAT the clone rides", got.Value)
	}
	if got.Placeholder != GuestGitHubTokenPlaceholder {
		t.Errorf("placeholder = %q, want the fixed %q every guest already holds",
			got.Placeholder, GuestGitHubTokenPlaceholder)
	}
	wantHosts := make([]string, 0, len(svc.Inject))
	for _, in := range svc.Inject {
		wantHosts = append(wantHosts, in.Domain)
	}
	if len(wantHosts) < 2 {
		t.Fatalf("the catalog entry names %d inject domains %v — the exactly-once "+
			"assertions below would prove nothing", len(wantHosts), wantHosts)
	}
	if !slices.Equal(got.Allow, wantHosts) {
		t.Errorf("allow = %v, want the catalog entry's %v", got.Allow, wantHosts)
	}
	if got.RequireTLSIdentity == nil || !*got.RequireTLSIdentity {
		t.Errorf("require TLS = %v, want explicitly true for an https repository", got.RequireTLSIdentity)
	}

	// The grant's destinations, exactly once each: github.com is the repo host
	// too, and the clone's rule and the grant's collapse rather than stack.
	for _, host := range wantHosts {
		if n := repoHostRules(runtime.Network, host); n != 1 {
			t.Errorf("%s has %d egress rules, want exactly 1", host, n)
		}
	}
}

// TestASnapshotCarriesTheSecretsButNeverRegistry: a snapshot boot re-registers
// the wire-substitution secrets it was handed — the disk kept the placeholders,
// so the new VM needs the values behind them — and their egress rides along,
// while the registry credential and pull policy stay structurally absent: a
// snapshot boot pulls nothing (SBX-24), and the substitution secrets are not
// pull auth.
func TestASnapshotCarriesTheSecretsButNeverRegistry(t *testing.T) {
	svc := repoServiceEntry(t)
	secret, err := NewCloneSecret("https://github.com/acme/topic.git", "the-real-pat")
	if err != nil {
		t.Fatal(err)
	}
	opts, err := createOptions(&sandbox.Config{}, "", "distributed-topic-tpc_01HZ", "", nil,
		&RegistryAuth{Username: "docker-user", Password: "dckr_pat_pull"}, secret, secret.ServiceSecret(svc), nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}

	if len(runtime.Secrets) != 2 {
		t.Fatalf("secrets = %d, want the clone secret and the grant on a snapshot boot", len(runtime.Secrets))
	}
	if runtime.Secrets[0].Placeholder != secret.Placeholder() {
		t.Errorf("clone placeholder = %q, want the secret's own", runtime.Secrets[0].Placeholder)
	}
	if runtime.Secrets[1].Placeholder != GuestGitHubTokenPlaceholder {
		t.Errorf("grant placeholder = %q, want the fixed %q the disk kept",
			runtime.Secrets[1].Placeholder, GuestGitHubTokenPlaceholder)
	}
	if n := repoHostRules(runtime.Network, "github.com"); n != 1 {
		t.Errorf("the repo host has %d egress rules, want exactly 1", n)
	}
	for _, in := range svc.Inject {
		if n := repoHostRules(runtime.Network, strings.ToLower(in.Domain)); n != 1 {
			t.Errorf("%s has %d egress rules, want exactly 1", in.Domain, n)
		}
	}

	// The asymmetry the snapshot rule is about: even handed a credential, a
	// snapshot boot takes no registry option and no pull policy.
	if runtime.RegistryAuth != nil {
		t.Fatalf("registry auth = %+v, want none from a snapshot", runtime.RegistryAuth)
	}
	if runtime.PullPolicy != microsandbox.PullPolicyDefault {
		t.Fatalf("pull policy = %q, want the default", runtime.PullPolicy)
	}
}

func TestOAuthOptionsContainOnlySentinelsAndAllowOAuthHosts(t *testing.T) {
	const supportHost = "downloads.claude.ai"
	grants := []sandbox.OAuthGrant{{
		Service: "anthropic", ID: sandbox.GrantID("tpc_oauth", "anthropic"),
		BrokerSocket:   "/run/distributed/oauth.sock",
		AccessSentinel: "access-sentinel", RefreshSentinel: "refresh-sentinel",
		OAuth: sandbox.OAuthService{
			TokenEndpoint: "https://platform.claude.com/v1/oauth/token",
			Inject:        []sandbox.Inject{{Domain: "api.anthropic.com"}},
			Fields:        sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
		},
	}}
	opts, err := createOptions(&sandbox.Config{
		ResolvedImage: testImage,
		Network: sandbox.Network{
			Allow: []string{supportHost},
		},
	}, "", "", "", grants, nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	if len(runtime.OAuthSecrets) != 1 {
		t.Fatalf("OAuth grants = %d; want one", len(runtime.OAuthSecrets))
	}
	grant := grants[0]
	got := runtime.OAuthSecrets[0]
	if got.BrokerEndpoint != grant.BrokerSocket || got.GrantID != grant.ID ||
		got.AccessSentinel != grant.AccessSentinel || got.RefreshSentinel != grant.RefreshSentinel ||
		got.AccessEnvVar == "" || got.RefreshEnvVar == "" {
		t.Fatalf("OAuth config = %+v", got)
	}
	if !slices.Equal(got.InjectHosts, []string{"api.anthropic.com"}) {
		t.Fatalf("OAuth inject hosts = %v, want only api.anthropic.com", got.InjectHosts)
	}
	wantHosts := map[string]bool{
		"api.anthropic.com":   false,
		"platform.claude.com": false,
		supportHost:           false,
	}
	for _, rule := range runtime.Network.Rules {
		if _, ok := wantHosts[rule.Destination]; ok {
			wantHosts[rule.Destination] = true
		}
	}
	for host, found := range wantHosts {
		if !found {
			t.Errorf("OAuth host %s is not allowed", host)
		}
	}
}

func TestOAuthMarkerIsRequiredOnlyForNativeOpenCodeAnthropic(t *testing.T) {
	for _, tc := range []struct {
		name   string
		native *sandbox.OpenCodeCredential
		want   bool
	}{
		{"claude", nil, false},
		{"opencode-anthropic", &sandbox.OpenCodeCredential{Integration: "anthropic", Method: "claude-max"}, true},
		{"opencode-openai", &sandbox.OpenCodeCredential{Integration: "openai", Method: "chatgpt-headless"}, false},
		{"opencode-xai", &sandbox.OpenCodeCredential{Integration: "xai", Method: "device"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := sandbox.OAuthGrant{Service: tc.name, ID: sandbox.GrantID("tpc_marker-g1", tc.name), BrokerSocket: "/run/distributed/oauth.sock", AccessSentinel: "marker-access", RefreshSentinel: "marker-refresh", OAuth: sandbox.OAuthService{OpenCode: tc.native, TokenEndpoint: "https://platform.claude.com/v1/oauth/token", Inject: []sandbox.Inject{{Domain: "api.anthropic.com"}}, Fields: sandbox.Fields{Access: "access_token", Refresh: "refresh_token"}}}
			opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", []sandbox.OAuthGrant{grant}, nil, nil, nil, nil, protocol.SandboxLogOff)
			if err != nil {
				t.Fatal(err)
			}
			var config microsandbox.SandboxConfig
			for _, option := range opts {
				option(&config)
			}
			if len(config.OAuthSecrets) != 1 || config.OAuthSecrets[0].RequireGrantMarker != tc.want {
				t.Fatalf("RequireGrantMarker must be %v for %s", tc.want, tc.name)
			}
		})
	}
}

// TestTwoOAuthGrantsBecomeTwoRuntimeGrants: a topic that selected two OAuth
// services carries one runtime grant each — its own broker grant id, its own
// inject hosts, its own sentinels and its own guest env vars — and both grants'
// destinations and token endpoints are in the egress policy.
func TestTwoOAuthGrantsBecomeTwoRuntimeGrants(t *testing.T) {
	grants := []sandbox.OAuthGrant{
		{
			Service: "anthropic", ID: sandbox.GrantID("tpc_two", "anthropic"),
			BrokerSocket:   "/run/distributed/oauth.sock",
			AccessSentinel: "anthropic-access", RefreshSentinel: "anthropic-refresh",
			OAuth: sandbox.OAuthService{
				TokenEndpoint: "https://platform.claude.com/v1/oauth/token",
				Inject:        []sandbox.Inject{{Domain: "api.anthropic.com", Scheme: sandbox.SchemeBearer}},
				Fields:        sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
			},
		},
		{
			Service: "opencode", ID: sandbox.GrantID("tpc_two", "opencode"),
			BrokerSocket:   "/run/distributed/oauth.sock",
			AccessSentinel: "opencode-access", RefreshSentinel: "opencode-refresh",
			OAuth: sandbox.OAuthService{
				TokenEndpoint: "https://console.opencode.ai/auth/device/token",
				Inject:        []sandbox.Inject{{Domain: "console.opencode.ai", Scheme: sandbox.SchemeBearer}},
				Fields:        sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
			},
		},
	}
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", grants,
		nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}

	if len(runtime.OAuthSecrets) != 2 {
		t.Fatalf("OAuth grants = %d; want one per selected service", len(runtime.OAuthSecrets))
	}
	for i, want := range grants {
		got := runtime.OAuthSecrets[i]
		if got.GrantID != want.ID || got.TokenEndpoint != want.OAuth.TokenEndpoint ||
			got.AccessSentinel != want.AccessSentinel || got.RefreshSentinel != want.RefreshSentinel {
			t.Errorf("grant %d = %+v, want the %s grant", i, got, want.Service)
		}
		if !slices.Equal(got.InjectHosts, []string{want.OAuth.Inject[0].Domain}) {
			t.Errorf("grant %d inject hosts = %v, want only %s", i, got.InjectHosts, want.OAuth.Inject[0].Domain)
		}
	}
	// The guest has one environment: two grants under one variable name would
	// leave the topic holding whichever was composed last, silently.
	first, second := runtime.OAuthSecrets[0], runtime.OAuthSecrets[1]
	if first.AccessEnvVar == second.AccessEnvVar || first.RefreshEnvVar == second.RefreshEnvVar {
		t.Errorf("two grants share a guest env var: %q/%q and %q/%q",
			first.AccessEnvVar, first.RefreshEnvVar, second.AccessEnvVar, second.RefreshEnvVar)
	}
	// The exact names, not just that they differ: they are what the fork
	// runtime is handed and what the design records.
	for _, want := range []struct{ got, name string }{
		{first.AccessEnvVar, "DISTRIBUTED_INTERNAL_OAUTH_ACCESS_ANTHROPIC"},
		{first.RefreshEnvVar, "DISTRIBUTED_INTERNAL_OAUTH_REFRESH_ANTHROPIC"},
		{second.AccessEnvVar, "DISTRIBUTED_INTERNAL_OAUTH_ACCESS_OPENCODE"},
		{second.RefreshEnvVar, "DISTRIBUTED_INTERNAL_OAUTH_REFRESH_OPENCODE"},
	} {
		if want.got != want.name {
			t.Errorf("guest env var = %q, want %q", want.got, want.name)
		}
	}

	wantHosts := map[string]bool{
		"api.anthropic.com":   false,
		"platform.claude.com": false,
		"console.opencode.ai": false,
	}
	for _, rule := range runtime.Network.Rules {
		if _, ok := wantHosts[rule.Destination]; ok {
			wantHosts[rule.Destination] = true
		}
	}
	for host, found := range wantHosts {
		if !found {
			t.Errorf("%s is not allowed; both grants' destinations must reach the policy", host)
		}
	}
}

// TestTwoGrantsThatCollideOnAGuestVariableRefuseTheBoot: catalog names are
// lower-case with `-` and `_`, and both separators become `_` in the guest
// variable, so two catalog entries can need one name.
// The boot is refused with both named, because a VM that came up anyway would
// hold one sentinel where two were asked for and say nothing.
func TestTwoGrantsThatCollideOnAGuestVariableRefuseTheBoot(t *testing.T) {
	entry := sandbox.OAuthService{
		TokenEndpoint: "https://console.acme.internal/oauth/token",
		Inject:        []sandbox.Inject{{Domain: "api.acme.internal", Scheme: sandbox.SchemeBearer}},
		Fields:        sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
	}
	grants := []sandbox.OAuthGrant{
		{
			Service: "acme-models", BrokerSocket: "/run/distributed/oauth.sock", OAuth: entry,
			AccessSentinel: "a1", RefreshSentinel: "r1",
		},
		{
			Service: "acme_models", BrokerSocket: "/run/distributed/oauth.sock", OAuth: entry,
			AccessSentinel: "a2", RefreshSentinel: "r2",
		},
	}
	_, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", grants,
		nil, nil, nil, nil, protocol.SandboxLogOff)
	if err == nil {
		t.Fatal("two services needing one guest variable booted anyway")
	}
	if !strings.Contains(err.Error(), "acme-models") || !strings.Contains(err.Error(), "acme_models") {
		t.Fatalf("error = %v, want both service names", err)
	}
}

// TestDeviceFlowGrantReachesTheRuntimeAndTheFirewall: a `flow: device` entry
// puts three endpoints into the world, not one. The runtime is told all three
// so it can tell the request it forwards untouched from the two it reads
// tokens out of, and the firewall opens all three hosts — a login whose code
// endpoint is unreachable is a guest sitting on a timeout with a catalog entry
// that looks entirely correct.
func TestDeviceFlowGrantReachesTheRuntimeAndTheFirewall(t *testing.T) {
	grants := []sandbox.OAuthGrant{{
		Service: "openai", ID: "tpc_device/openai", BrokerSocket: "/run/distributed/oauth.sock",
		AccessSentinel: "access-sentinel", RefreshSentinel: "refresh-sentinel",
		OAuth: sandbox.OAuthService{
			TokenEndpoint: "https://auth.openai.com/oauth/token",
			Flow:          sandbox.FlowDevice,
			Device: &sandbox.DeviceFlow{
				CodeEndpoint: "https://device.openai.example/usercode",
				PollEndpoint: "https://poll.openai.example/token",
				PollSecrets:  []string{"authorization_code", "code_verifier"},
			},
			Inject: []sandbox.Inject{{Domain: "api.openai.com", Scheme: sandbox.SchemeBearer}},
			Fields: sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
		},
	}}
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", grants,
		nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}

	if len(runtime.OAuthSecrets) != 1 {
		t.Fatalf("OAuth grants = %d; want one", len(runtime.OAuthSecrets))
	}
	got := runtime.OAuthSecrets[0]
	// The grant id names the topic as well as the service: the broker socket is
	// the node's, and the sentinels it reports back are one topic's.
	if got.GrantID != "tpc_device/openai" {
		t.Errorf("grant id = %q; want the topic and the service", got.GrantID)
	}
	if got.DeviceCodeEndpoint != "https://device.openai.example/usercode" {
		t.Errorf("device code endpoint = %q", got.DeviceCodeEndpoint)
	}
	if got.PollEndpoint != "https://poll.openai.example/token" {
		t.Errorf("poll endpoint = %q", got.PollEndpoint)
	}
	if !slices.Equal(got.PollSecretFields, []string{"authorization_code", "code_verifier"}) {
		t.Errorf("poll secret fields = %v", got.PollSecretFields)
	}

	// Every endpoint's host, the inject domain, DNS — and nothing else. The
	// positive half is what a device login needs: one whose code endpoint the
	// firewall never opened is a guest sitting on a timeout with a catalog
	// entry that reads as correct. The negative half is what the rule "the
	// service opens its own endpoints and no more" means, and it is only
	// checkable where the endpoints are on hosts of their own — the real-VM
	// device login serves all three from one fixture, so it cannot ask this.
	wantHosts := map[string]bool{
		"api.openai.com:443":        false,
		"auth.openai.com:443":       false,
		"device.openai.example:443": false,
		"poll.openai.example:443":   false,
		"host:53":                   false,
	}
	for _, rule := range runtime.Network.Rules {
		if rule.Direction != microsandbox.PolicyDirectionEgress || rule.Action != microsandbox.PolicyActionAllow {
			continue
		}
		opened := rule.Destination + ":" + rule.Port
		if _, wanted := wantHosts[opened]; !wanted {
			t.Errorf("%s is allowed; a device grant opens its own endpoints and nothing else", opened)
			continue
		}
		wantHosts[opened] = true
	}
	for host, found := range wantHosts {
		if !found {
			t.Errorf("%s is not allowed; every endpoint of the flow has to be reachable", host)
		}
	}
}

// TestACodeFlowGrantCarriesNoDeviceEndpoints: the device pair travels only for
// a device flow. Set on a code-flow grant, the runtime would treat two more
// URLs as part of the protocol it reads tokens out of.
func TestACodeFlowGrantCarriesNoDeviceEndpoints(t *testing.T) {
	grants := []sandbox.OAuthGrant{{
		Service: "anthropic", ID: "tpc_code/anthropic", BrokerSocket: "/run/distributed/oauth.sock",
		AccessSentinel: "a", RefreshSentinel: "r",
		OAuth: sandbox.OAuthService{
			TokenEndpoint: "https://platform.claude.com/v1/oauth/token",
			Inject:        []sandbox.Inject{{Domain: "api.anthropic.com", Scheme: sandbox.SchemeBearer}},
			Fields:        sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
		},
	}}
	opts, err := createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "", grants,
		nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		t.Fatal(err)
	}
	var runtime microsandbox.SandboxConfig
	for _, option := range opts {
		option(&runtime)
	}
	got := runtime.OAuthSecrets[0]
	if got.DeviceCodeEndpoint != "" || got.PollEndpoint != "" || len(got.PollSecretFields) != 0 {
		t.Errorf("a code-flow grant carries device endpoints: %+v", got)
	}
}

// TestMintEndpointsReachTheRuntimeAndNeedNoExtraEgress: the mint list travels to
// the runtime and the firewall gains nothing by it.
//
// That is a guarantee rather than a coincidence, and it is `Catalog.Validate`
// that makes it one: a mint endpoint whose host *and port* are not already
// opened by the service's own network.allow lines, inject domains or endpoints
// is refused there, so by the time one reaches this function the route exists. The
// non-443 half of it is covered where it is enforced —
// `TestAMintEndpointMayNameTheTokenEndpointsHost` and the "port nothing opens"
// case in `TestCatalogDocumentRejects`, both in `daemon/sandbox`. What is asserted
// here is that this function adds nothing, because a widening slipped in "just
// in case" would open a host on the strength of a field that never needed it.
func TestMintEndpointsReachTheRuntimeAndNeedNoExtraEgress(t *testing.T) {
	oauth := sandbox.OAuthService{
		TokenEndpoint: "https://platform.claude.com/v1/oauth/token",
		Inject:        []sandbox.Inject{{Domain: "api.anthropic.com", Scheme: sandbox.SchemeBearer}},
		Fields:        sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
		Mint: []sandbox.MintEndpoint{{
			Host: "api.anthropic.com", Path: "/api/oauth/claude_cli/create_api_key", Field: "raw_key",
		}},
	}
	grants := []sandbox.OAuthGrant{{
		Service: "anthropic", ID: "tpc_mint/anthropic", BrokerSocket: "/run/distributed/oauth.sock",
		AccessSentinel: "access-sentinel", RefreshSentinel: "refresh-sentinel", OAuth: oauth,
	}}
	runtime := runtimeConfig(t)(createOptions(&sandbox.Config{ResolvedImage: testImage},
		"", "", "", grants, nil, nil, nil, nil, protocol.SandboxLogOff))

	if len(runtime.OAuthSecrets) != 1 {
		t.Fatalf("OAuth grants = %d; want one", len(runtime.OAuthSecrets))
	}
	got := runtime.OAuthSecrets[0].MintEndpoints
	// The port is sent explicitly rather than left as the runtime's zero
	// default, because it is the port the catalog checked the firewall opens.
	want := []microsandbox.OAuthMintEndpoint{{
		Host: "api.anthropic.com", Path: "/api/oauth/claude_cli/create_api_key",
		Field: "raw_key", Port: 443,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mint endpoints = %+v; want %+v", got, want)
	}

	// The same grant with no mint list produces the same firewall, so the mint
	// endpoint is proven to add nothing rather than merely to add nothing
	// visible.
	bare := oauth
	bare.Mint = nil
	without := runtimeConfig(t)(createOptions(&sandbox.Config{ResolvedImage: testImage}, "", "", "",
		[]sandbox.OAuthGrant{{
			Service: "anthropic", ID: "tpc_mint/anthropic", BrokerSocket: "/run/distributed/oauth.sock",
			AccessSentinel: "access-sentinel", RefreshSentinel: "refresh-sentinel", OAuth: bare,
		}}, nil, nil, nil, nil, protocol.SandboxLogOff))
	if !reflect.DeepEqual(runtime.Network.Rules, without.Network.Rules) {
		t.Errorf("the mint endpoint changed the firewall:\n with %+v\n without %+v",
			runtime.Network.Rules, without.Network.Rules)
	}
	if len(without.OAuthSecrets[0].MintEndpoints) != 0 {
		t.Errorf("a grant with no mint endpoints carries %+v", without.OAuthSecrets[0].MintEndpoints)
	}
}

// TestAMintEndpointsPortTravels: an absent port is 443, and a grant whose host
// is served on another port says so in this field alone — the other endpoints
// carry theirs in their URL. Both reach the runtime as a number, because what
// travels is the port the catalog checked the firewall opens rather than a zero
// standing in for one.
func TestAMintEndpointsPortTravels(t *testing.T) {
	port := 8443
	grants := []sandbox.OAuthGrant{{
		Service: "acme", ID: "tpc_mint/acme", BrokerSocket: "/run/distributed/oauth.sock",
		AccessSentinel: "a", RefreshSentinel: "r",
		OAuth: sandbox.OAuthService{
			TokenEndpoint: "https://auth.acme.dev:8443/oauth/token",
			Inject:        []sandbox.Inject{{Domain: "api.acme.dev", Scheme: sandbox.SchemeBearer}},
			Fields:        sandbox.Fields{Access: "access_token", Refresh: "refresh_token"},
			Mint: []sandbox.MintEndpoint{
				{Host: "auth.acme.dev", Path: "/v1/keys", Field: "raw_key", Port: &port},
				{Host: "api.acme.dev", Path: "/v1/keys", Field: "raw_key"},
			},
		},
	}}
	runtime := runtimeConfig(t)(createOptions(&sandbox.Config{ResolvedImage: testImage},
		"", "", "", grants, nil, nil, nil, nil, protocol.SandboxLogOff))
	got := runtime.OAuthSecrets[0].MintEndpoints
	if len(got) != 2 || got[0].Port != 8443 || got[1].Port != 443 {
		t.Fatalf("mint endpoint ports = %+v; want the named port and the 443 an absent one resolves to", got)
	}
}
