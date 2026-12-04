package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// testCatalog adds the sample's sentry service to an isolated shipped catalog.
func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	cat, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cat.Services["sentry"] = Service{Static: &StaticService{
		Env: "SENTRY_AUTH_TOKEN", Inject: []Inject{{Domain: "sentry.io", Scheme: SchemeBearer}},
	}}
	if err := cat.Validate(); err != nil {
		t.Fatalf("fixture catalog: %v", err)
	}
	return cat
}

// write puts a sandbox.yaml in a directory of its own and returns its path.
func write(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "sandbox.yaml")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestLoadImplementedSample keeps one complete example of the syntax the shipped
// catalog accepts.
func TestLoadImplementedSample(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "sample.sandbox.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	file := write(t, string(body))

	cat, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(file, cat)
	if err != nil {
		t.Fatalf("the implemented sample must load: %v", err)
	}

	if cfg.Image.Const() != "ghcr.io/acme/payments-api-dev:latest" {
		t.Errorf("image = %q", cfg.Image.Const())
	}
	if cfg.CPUs == nil || *cfg.CPUs != 2 {
		t.Errorf("cpus = %v", cfg.CPUs)
	}
	if cfg.Memory == nil || *cfg.Memory != 2048 {
		t.Errorf("memory = %v", cfg.Memory)
	}
	if got := cfg.Host.Expose; len(got) != 1 || got[0] != "compose.override.yaml" {
		t.Errorf("host.expose = %v", got)
	}
	if len(cfg.Setup) != 2 || cfg.Setup[1] != "pnpm install" {
		t.Errorf("setup = %v", cfg.Setup)
	}
	if len(cfg.Network.Allow) != 3 || cfg.Network.Allow[1] != ".docker.io" {
		t.Errorf("network.allow = %v", cfg.Network.Allow)
	}
	if cfg.Env.Vars["NODE_ENV"] != "development" {
		t.Errorf("env.vars = %v", cfg.Env.Vars)
	}
	if len(cfg.Env.Files) != 2 {
		t.Fatalf("env.files = %v", cfg.Env.Files)
	}
	if cfg.Env.Files[0].Path != ".env.development" || cfg.Env.Files[0].Optional {
		t.Errorf("env.files[0] = %+v; files are required by default", cfg.Env.Files[0])
	}
	if cfg.Env.Files[1].Path != ".env.local" || !cfg.Env.Files[1].Optional {
		t.Errorf("env.files[1] = %+v", cfg.Env.Files[1])
	}
	if len(cfg.Secrets.Sources) != 1 || cfg.Secrets.Sources[0] != ".env.secrets" {
		t.Errorf("secrets.sources = %v", cfg.Secrets.Sources)
	}
	// The sample selects `github` and declares the claude-code harness; the
	// harness's own login is composed in front of it, and the sample never
	// names it.
	if !slices.Equal(cfg.Secrets.Services, []string{"anthropic", "github"}) {
		t.Errorf("secrets.services = %v", cfg.Secrets.Services)
	}
	if got := cfg.Secrets.Allow["STRIPE_TEST_KEY"]; len(got) != 1 || got[0] != "api.stripe.com" {
		t.Errorf("secrets.allow = %v", cfg.Secrets.Allow)
	}
	if len(cfg.Integrations.Profiles) != 2 || len(cfg.Integrations.Registries) != 1 {
		t.Fatalf("integrations = %+v", cfg.Integrations)
	}
	staging := cfg.Integrations.Profiles["staging"]
	if !staging.GCP.Create || staging.GCP.ServiceAccount != "deployer@staging-project.iam.gserviceaccount.com" || staging.GCP.DefaultProject != "staging-project" {
		t.Errorf("generated staging identity = %+v", staging.GCP)
	}
	if len(staging.GCP.Bindings) != 2 || staging.GCP.Bindings[0].Repository != "images" || staging.GCP.Bindings[1].Bucket != "staging-state" {
		t.Errorf("resource-scoped IAM = %+v", staging.GCP.Bindings)
	}
	if !slices.Equal(staging.Network.Allow, []string{"storage.googleapis.com:443", "artifactregistry.googleapis.com:443"}) {
		t.Errorf("profile network = %+v", staging.Network)
	}
	production := cfg.Integrations.Profiles["production"]
	if production.GCP.Create || production.Terraform.Output != "" || production.GCP.ServiceAccount != "reader@production-project.iam.gserviceaccount.com" {
		t.Errorf("existing production identity = %+v", production)
	}
	registry := cfg.Integrations.Registries[0]
	if registry.Host != "europe-west1-docker.pkg.dev" || registry.GCP.ServiceAccount != "image-reader@staging-project.iam.gserviceaccount.com" || registry.Terraform.Output != staging.Terraform.Output || staging.Terraform.Output != "infrastructure/staging/vault.tf" {
		t.Errorf("separate registry identity with combined output = %+v", registry)
	}
}

func TestLoadAccepts(t *testing.T) {
	cat := testCatalog(t)
	for _, tc := range []struct{ name, body string }{
		{"empty file: the file's presence is the opt-in", ""},
		{"comments only", "# nothing to say\n"},
		{"suffix host with a port", "network:\n  allow: [.acme.dev:8443]\n"},
		{"a source a selected service's value is read out of", "secrets:\n  sources: [.env.secrets]\n  services: [sentry]\n"},
		{"nested expose path", "host:\n  expose: [config/dev/compose.yaml]\n"},
		{"a dot-segment that does not escape", "host:\n  expose: [./compose.yaml]\n"},
		{"a static catalog service", "secrets:\n  services: [github]\n"},
		// One grant per OAuth service, so two of them is a topic with two
		// grants rather than a config the runtime cannot express.
		{"an OAuth service beside a static one", "secrets:\n  services: [opencode, github]\n"},
		// github-copilot is a login no harness carries, by the exclusion below,
		// so it is a project's to select exactly as it was before the rule.
		{"the excluded copilot login, selected by the project", "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\nsecrets:\n  services: [github-copilot]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(write(t, tc.body), cat); err != nil {
				t.Fatalf("want accepted, got %v", err)
			}
		})
	}
}

func TestLoadRejects(t *testing.T) {
	cat := testCatalog(t)
	for _, tc := range []struct{ name, body, want string }{
		{
			"an unknown key",
			"imagе: alpine\n", // Cyrillic е — the typo class strict decoding exists for
			"field imag",
		},
		{
			"an unknown nested key",
			"network:\n  deny: [evil.example]\n",
			"field deny",
		},
		{
			"a service that is not in the catalog",
			"secrets:\n  services: [github, stripe]\n",
			`secrets.services[1]: "stripe" is not in the service catalog`,
		},
		{
			"an OpenCode login on a topic that does not declare opencode",
			"image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  services: [xai]\n",
			`secrets.services[0]: "xai" is an OpenCode login — declare opencode in harnesses`,
		},
		{
			"the Claude Code login on the default image",
			"secrets:\n  services: [anthropic]\n",
			`secrets.services[0]: "anthropic" is the Claude Code login — declare claude-code in harnesses`,
		},
		{
			"the Claude Code login on a topic that declares only opencode",
			"image: ghcr.io/acme/dev:1\nharnesses: [opencode]\nsecrets:\n  services: [anthropic]\n",
			`secrets.services[0]: "anthropic" is the Claude Code login — declare claude-code in harnesses`,
		},
		{
			"an OpenCode login on the default image",
			"secrets:\n  services: [github-copilot]\n",
			`secrets.services[0]: "github-copilot" is an OpenCode login — declare opencode in harnesses`,
		},
		{
			"a service listed twice",
			"secrets:\n  services: [opencode, github, opencode]\n",
			`secrets.services[2]: "opencode" is listed twice`,
		},
		{
			"a service the catalog refuses",
			"secrets:\n  services: [amazon-bedrock]\n",
			`secrets.services[0]: "amazon-bedrock" cannot be granted to a sandbox: Bedrock signs each request body with SigV4`,
		},
		{
			"the network-only Claude Desktop entry",
			"secrets:\n  services: [claude-desktop]\n",
			`secrets.services[0]: "claude-desktop" grants no credential — the topic's Claude Desktop switch opens its hosts`,
		},
		{
			"a secret allowed nowhere",
			"secrets:\n  allow:\n    STRIPE_TEST_KEY: []\n",
			"secrets.allow[STRIPE_TEST_KEY]: no hosts",
		},
		{
			"a secret name that is not an env name",
			"secrets:\n  allow:\n    stripe key: [api.stripe.com]\n",
			"secrets.allow: \"stripe key\" is not a valid environment variable name",
		},
		{
			"a secret host that is not a hostname",
			"secrets:\n  allow:\n    STRIPE_TEST_KEY: [\"https://api.stripe.com\"]\n",
			"secrets.allow[STRIPE_TEST_KEY][0]",
		},
		{
			"an exposed path that has a .. segment",
			"host:\n  expose: [../../.ssh/id_ed25519]\n",
			"host.expose[0]: ../../.ssh/id_ed25519 has a .. segment",
		},
		{
			"an exposed path that escapes in the middle",
			"host:\n  expose: [config/../../secrets]\n",
			"has a .. segment",
		},
		{
			// Refused even though it resolves inside the checkout: the schema an
			// operator's editor reads cannot resolve a path, so a rule the two
			// could disagree about is not a rule worth having (SBX-04.6).
			"an exposed path with a .. segment that stays inside",
			"host:\n  expose: [config/../fixtures]\n",
			"host.expose[0]: config/../fixtures has a .. segment",
		},
		{
			"an absolute exposed path",
			"host:\n  expose: [/etc/passwd]\n",
			"is absolute",
		},
		{
			"an exposed path under a home directory",
			"host:\n  expose: [~/.aws/credentials]\n",
			"starts at a home directory",
		},
		{
			"an empty exposed path",
			"host:\n  expose: [\"\"]\n",
			"host.expose[0]: path is empty",
		},
		{
			"an empty setup command",
			"setup:\n  - pnpm install\n  - \"   \"\n",
			"setup[1]: command is empty",
		},
		{
			"zero cpus",
			"cpus: 0\n",
			"cpus: must be positive",
		},
		{
			"negative memory",
			"memory: -512\n",
			"memory: must be positive",
		},
		{
			"a network entry that is a URL",
			"network:\n  allow: [https://registry.npmjs.org]\n",
			"network.allow[0]: https://registry.npmjs.org is not a hostname",
		},
		{
			"a project network entry that is an IPv4 address",
			"network:\n  allow: [192.0.2.1:8443]\n",
			"network.allow[0]: 192.0.2.1:8443 is an IP address; only hostnames are allowed",
		},
		{
			"a project network entry that is a bare IPv6 address",
			"network:\n  allow: [2001:db8::1]\n",
			"network.allow[0]: 2001:db8::1 is an IP address; only hostnames are allowed",
		},
		{
			"a project network entry that is a bracketed IPv6 address",
			"network:\n  allow: ['[2001:db8::1]:8443']\n",
			"network.allow[0]: [2001:db8::1]:8443 is an IP address; only hostnames are allowed",
		},
		{
			"a network entry that widens an address to a CIDR",
			"network:\n  allow: [192.0.2.0/24]\n",
			"network.allow[0]: 192.0.2.0/24 is not a hostname",
		},
		{
			"a secret destination that is an IP address",
			"secrets:\n  allow:\n    TOKEN: [192.0.2.1]\n",
			"secrets.allow[TOKEN][0]: 192.0.2.1 is an IP address; only hostnames are allowed",
		},
		{
			"a network entry with port zero",
			"network:\n  allow: [api.acme.dev:0]\n",
			"port must be a number between 1 and 65535",
		},
		{
			"a network entry with a port above the range",
			"network:\n  allow: [api.acme.dev:99999]\n",
			"port must be a number between 1 and 65535",
		},
		{
			"a network entry with an empty port",
			"network:\n  allow: [\"api.acme.dev:\"]\n",
			"api.acme.dev: is not a hostname",
		},
		{
			"an image under the node's own built-image prefix",
			"image: distributed-build/tpc_other:latest\nharnesses:\n  - claude-code\n",
			"is a reference the node mints for its own builds",
		},
		{
			"an image with surrounding whitespace",
			"image: \"  alpine:3.19 \"\n",
			"image: \"  alpine:3.19 \" is empty or has surrounding whitespace",
		},
		{
			"a bare suffix",
			"network:\n  allow: [.dev]\n",
			"a leading-dot suffix needs a domain",
		},
		{
			"a single-label network entry",
			"network:\n  allow: [localhost]\n",
			"network.allow[0]: localhost: hostname must include a domain",
		},
		{
			"a single-label network entry the runtime reads as a group",
			"network:\n  allow: [host]\n",
			"network.allow[0]: host: hostname must include a domain",
		},
		{
			"a single-label secret destination",
			"secrets:\n  sources: [.env.secrets]\n  allow:\n    STRIPE_TEST_KEY: [intranet]\n",
			"secrets.allow[STRIPE_TEST_KEY][0]: intranet: hostname must include a domain",
		},
		{
			"a selected service's value that the project also declares",
			"secrets:\n  sources: [.env.secrets]\n  services: [sentry]\n  allow:\n    SENTRY_AUTH_TOKEN: [sentry.io]\n",
			`secrets.services[0]: "sentry" provides SENTRY_AUTH_TOKEN, which secrets.allow also declares`,
		},
		{
			"sources nothing would read",
			"secrets:\n  sources: [.env.secrets]\n",
			"secrets.sources: nothing would be read out of .env.secrets",
		},
		{
			"sources read only by the repo service, whose value is the hub's",
			"secrets:\n  sources: [.env.secrets]\n  services: [github]\n",
			"secrets.sources: nothing would be read out of .env.secrets",
		},
		{
			"an empty network entry",
			"network:\n  allow: [\"\"]\n",
			"network.allow[0]: host is empty",
		},
		{
			"an env var name that is not an env name",
			"env:\n  vars:\n    NODE-ENV: development\n",
			"env.vars: \"NODE-ENV\" is not a valid environment variable name",
		},
		{
			"an env file that has a .. segment",
			"env:\n  files:\n    - path: ../.env\n",
			"env.files[0].path: ../.env has a .. segment",
		},
		{
			"an absolute secrets source",
			"secrets:\n  sources: [/etc/secrets.env]\n",
			"secrets.sources[0]: /etc/secrets.env is absolute",
		},
		{
			"one file in both roles",
			"env:\n  files:\n    - path: .env.secrets\nsecrets:\n  sources: [.env.secrets]\n",
			"one file, one role",
		},
		{
			"a secrets source re-exposed to the VM",
			"host:\n  expose: [.env.secrets]\nsecrets:\n  sources: [./.env.secrets]\n",
			"is a secrets source and must not be exposed to the VM",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(write(t, tc.body), cat)
			if err == nil {
				t.Fatalf("want an error mentioning %q, got none", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// TestASelectedStaticServiceBecomesADeclaredSecret: selecting a static catalog
// entry is how a project asks for that service's value, so the entry has to
// arrive where every declared secret already goes — the same missing-value
// failure, the same guest placeholder, the same destinations. Before it did,
// every static entry but the repo service was accepted and then skipped when
// the VM was composed: no value, no placeholder, no error.
func TestASelectedStaticServiceBecomesADeclaredSecret(t *testing.T) {
	t.Parallel()

	cfg, err := Load(write(t, "secrets:\n  sources: [.env.secrets]\n  services: [sentry]\n"), testCatalog(t))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	hosts, ok := cfg.Secrets.Allow["SENTRY_AUTH_TOKEN"]
	if !ok {
		t.Fatalf("secrets.allow = %v, want the sentry entry's env name in it", cfg.Secrets.Allow)
	}
	if !slices.Equal(hosts, []string{"sentry.io"}) {
		t.Errorf("SENTRY_AUTH_TOKEN may travel to %v, want the catalog's inject domains", hosts)
	}
	if got := cfg.ServiceSecrets["SENTRY_AUTH_TOKEN"]; got != "sentry" {
		t.Errorf("SENTRY_AUTH_TOKEN came from %q, want the service that contributed it", got)
	}
}

// TestTheRepoServiceIsNotADeclaredSecret: the repo service's value is the hub's
// per-repo PAT, paired with the catalog entry at preparation. A project cannot
// provision it from a source file, so it must not look like one it forgot.
func TestTheRepoServiceIsNotADeclaredSecret(t *testing.T) {
	t.Parallel()

	cfg, err := Load(write(t, "secrets:\n  services: [github]\n"), testCatalog(t))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.Secrets.Allow) != 0 {
		t.Errorf("secrets.allow = %v, want nothing: the repo service's value is the hub's", cfg.Secrets.Allow)
	}
}

// TestNoDocumentWritesAComputedField: ServiceSecrets is filled in from the
// catalog and ResolvedImage by the preparation — never read from the file.
// Strict decoding must therefore refuse them as keys, or an operator could
// hand-write the provenance a failure message relies on, or the reference
// a VM boots.
func TestNoDocumentWritesAComputedField(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"ServiceSecrets", "serviceSecrets", "servicesecrets"} {
		if _, err := Parse([]byte(key+":\n  X: sentry\n"), testCatalog(t)); err == nil {
			t.Errorf("%s was accepted as a document key", key)
		}
	}
	for _, key := range []string{"ResolvedImage", "resolvedImage", "resolvedimage"} {
		if _, err := Parse([]byte(key+": ghcr.io/acme/dev:1\n"), testCatalog(t)); err == nil {
			t.Errorf("%s was accepted as a document key", key)
		}
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "sandbox.yaml"), testCatalog(t))
	if err == nil {
		t.Fatal("want an error for a file that is not there")
	}
	if !os.IsNotExist(err) && !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("error does not say the file is missing: %v", err)
	}
}

func TestValidateNeedsACatalog(t *testing.T) {
	cfg := &Config{}
	if err := cfg.Validate(nil); err == nil {
		t.Fatal("want an error: there is nothing to check secrets.services against")
	}
}

// The execution-profile rule: a harness is installed by a project image, so
// harnesses is valid only beside image or build, and optional there.
func TestHarnessesDeclareWhatAProjectImageInstalls(t *testing.T) {
	t.Parallel()

	catalog := testCatalog(t)
	const needsImage = "a harness is installed by a project image"
	cases := map[string]struct {
		yaml string
		want string
	}{
		"custom image with harnesses": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses:\n  - claude-code\n  - opencode\n",
		},
		"custom image without harnesses": {
			yaml: "image: ghcr.io/acme/dev:1\n",
		},
		"custom image with an empty list": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: []\n",
		},
		"build without harnesses": {
			yaml: "build:\n  dockerfile: .distributed/Dockerfile\n",
		},
		"build with harnesses": {
			yaml: "build:\n  dockerfile: .distributed/Dockerfile\nharnesses:\n  - claude-code\n",
		},
		"image and build together": {
			yaml: "image: ghcr.io/acme/dev:1\nbuild:\n  dockerfile: Dockerfile\nharnesses:\n  - claude-code\n",
		},
		"build dockerfile escaping the checkout": {
			yaml: "build:\n  dockerfile: ../elsewhere/Dockerfile\nharnesses:\n  - claude-code\n",
			want: "has a .. segment",
		},
		"harnesses on the default image": {
			yaml: "harnesses:\n  - claude-code\n",
			want: needsImage,
		},
		"an unknown harness on the default image": {
			yaml: "harnesses:\n  - cursor\n",
			want: needsImage,
		},
		"an empty list on the default image": {
			yaml: "harnesses: []\n",
		},
		"a harness this release does not ship": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses:\n  - cursor\n",
			want: "not a harness this release ships",
		},
		"a harness declared twice": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses:\n  - claude-code\n  - claude-code\n",
			want: "declared twice",
		},
		"no image and no harnesses": {
			yaml: "# default image, no harness\n",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(c.yaml), catalog)
			if c.want == "" {
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// A hub layer validated alone may declare harnesses: the image or build that
// installs them can come from the checkout's document.
func TestCheckAcceptsHarnessesInALayerWithoutAnImage(t *testing.T) {
	t.Parallel()

	if err := Check([]byte("harnesses: [opencode]\n")); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if err := Check([]byte("harnesses: [cursor]\n")); err == nil || !strings.Contains(err.Error(), "not a harness this release ships") {
		t.Fatalf("Check of an unknown harness = %v", err)
	}
	cfg, err := Compose([]byte("image: ghcr.io/acme/dev:1\n"), []byte("harnesses: [opencode]\n"), testCatalog(t))
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if !slices.Equal(cfg.Harnesses, []string{"opencode"}) {
		t.Fatalf("composed harnesses = %v", cfg.Harnesses)
	}
	if _, err := Compose(nil, []byte("harnesses: [opencode]\n"), testCatalog(t)); err == nil || !strings.Contains(err.Error(), "a harness is installed by a project image") {
		t.Fatalf("Compose without an image = %v", err)
	}
}

// The list this package checks declarations against is the protocol's, and a
// harness added there without a decision here should fail loudly.
func TestShippedHarnessesAgreeWithTheProtocol(t *testing.T) {
	t.Parallel()

	want := []string{string(protocol.HarnessClaudeCode), string(protocol.HarnessOpenCode)}
	if !slices.Equal(shippedHarnessNames(), want) {
		t.Fatalf("shippedHarnesses = %v, protocol ships %v", shippedHarnessNames(), want)
	}
}

func TestHarnessBinaryNamesEachShippedHarnessExecutable(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]string{"claude-code": "claude", "opencode": "opencode"} {
		if got, ok := HarnessBinary(name); !ok || got != want {
			t.Fatalf("HarnessBinary(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
	if got, ok := HarnessBinary("cursor"); ok {
		t.Fatalf("HarnessBinary(cursor) = %q, want no shipped harness", got)
	}
}

func TestRetainedProfileKeepsItsHarnessesAndLogins(t *testing.T) {
	t.Parallel()
	catalog := testCatalog(t)
	openCodeLogins := []string{"opencode-anthropic", "openai", "xai"}
	cfg, err := Compose(nil, []byte("image: dev:1\nharnesses: [opencode]\n"), catalog)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Harnesses, []string{"opencode"}) || !slices.Equal(cfg.Secrets.Services, openCodeLogins) {
		t.Fatalf("fresh profile = %v, services = %v", cfg.Harnesses, cfg.Secrets.Services)
	}
	restart, err := ComposeRetainingBuild(nil, []byte("image: dev:2\nharnesses: [claude-code]"), catalog, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(restart.Harnesses, cfg.Harnesses) || !slices.Equal(restart.Secrets.Services, openCodeLogins) {
		t.Fatalf("retained profile = %v, services = %v", restart.Harnesses, restart.Secrets.Services)
	}
}

// A stored default-image topic that narrowed its harnesses is refused at
// Restart: its applied declaration names a harness without a project image.
func TestRetainedDefaultImageHarnessesAreRefused(t *testing.T) {
	t.Parallel()
	applied, err := Decode([]byte("harnesses: [claude-code]\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ComposeRetainingBuild(nil, []byte("network: {}"), testCatalog(t), applied)
	if err == nil || !strings.Contains(err.Error(), "a harness is installed by a project image") {
		t.Fatalf("restart of a narrowed default topic = %v", err)
	}
}

// TestSelectingAHarnessSelectsItsLogins: a topic's logins come off its harness
// list and nothing else. A configuration without the key declares no harness
// and selects no login; a custom image composes what it declares.
func TestSelectingAHarnessSelectsItsLogins(t *testing.T) {
	t.Parallel()

	catalog := testCatalog(t)
	for name, c := range map[string]struct {
		yaml string
		want []string
	}{
		"the default image declares no harness": {
			yaml: "",
			want: nil,
		},
		"a custom image without the key": {
			yaml: "image: ghcr.io/acme/dev:1\n",
			want: nil,
		},
		"a custom image declaring claude-code alone": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n",
			want: []string{"anthropic"},
		},
		"a custom image declaring opencode alone": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\n",
			want: []string{"opencode-anthropic", "openai", "xai"},
		},
		"the project's own selections come after the logins": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  services: [github]\n",
			want: []string{"anthropic", "github"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := Parse([]byte(c.yaml), catalog)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !slices.Equal(cfg.Secrets.Services, c.want) {
				t.Fatalf("secrets.services = %v, want %v", cfg.Secrets.Services, c.want)
			}
		})
	}
}

// TestTheProjectsOwnSecretOutranksAHarnessLogin: a project that declares a
// secret toward a login's inject host keeps that host. The fork resolves one
// credential per host, and Claude Code reads ANTHROPIC_API_KEY, so a project
// that provisioned one has already said how its topic signs in — composing the
// grant beside it would be two claims on one connection, which is what took
// github.com down.
//
// The login is withheld, never silently: WithheldLogins is what the node says
// at preparation.
func TestTheProjectsOwnSecretOutranksAHarnessLogin(t *testing.T) {
	t.Parallel()

	catalog := testCatalog(t)
	for name, c := range map[string]struct {
		yaml     string
		want     []string
		withheld []WithheldLogin
	}{
		"a secret toward the login's inject host": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.env.secrets]\n  allow:\n    ANTHROPIC_API_KEY: [api.anthropic.com]\n",
			want: nil,
			withheld: []WithheldLogin{
				{Service: "anthropic", Host: "api.anthropic.com", Claim: "ANTHROPIC_API_KEY"},
			},
		},
		"a suffix that covers it": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.env.secrets]\n  allow:\n    ANTHROPIC_API_KEY: [.anthropic.com]\n",
			want: nil,
			withheld: []WithheldLogin{
				{Service: "anthropic", Host: "api.anthropic.com", Claim: "ANTHROPIC_API_KEY"},
			},
		},
		// The point of the rule being about the host and not about the
		// service: a project secret going somewhere else takes nothing.
		"a secret toward a different host": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.env.secrets]\n  allow:\n    STRIPE_KEY: [api.stripe.com]\n",
			want: []string{"anthropic"},
		},
		// A port the project wrote is not part of the claim. The runtime is
		// handed these hosts with their ports stripped and substitutes toward
		// every connection to them, so reading this entry the firewall's way —
		// "port 8443, not 443, so not a claim" — would compose the login into a
		// host the project is already substituting toward, silently.
		"a claim carrying a port": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.env.secrets]\n  allow:\n    ANTHROPIC_API_KEY: [api.anthropic.com:8443]\n",
			want: nil,
			withheld: []WithheldLogin{
				{Service: "anthropic", Host: "api.anthropic.com", Claim: "ANTHROPIC_API_KEY"},
			},
		},
		// The catalog's support host is not an inject domain, so a project
		// claiming it takes no login: the grant never substitutes there.
		"a secret toward the entry's support host": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.env.secrets]\n  allow:\n    DOWNLOADS: [downloads.claude.ai]\n",
			want: []string{"anthropic"},
		},
		// One harness's login yields and the others do not: precedence is per
		// login, not per topic.
		"one login of several": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\nsecrets:\n  sources: [.env.secrets]\n  allow:\n    ANTHROPIC_API_KEY: [api.anthropic.com]\n",
			want: []string{"openai", "xai"},
			withheld: []WithheldLogin{
				{Service: "opencode-anthropic", Host: "api.anthropic.com", Claim: "ANTHROPIC_API_KEY"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := Parse([]byte(c.yaml), catalog)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			// The project's own selections are appended after the logins, and
			// this fixture selects none, so the composed list is the logins.
			if !slices.Equal(cfg.Secrets.Services, c.want) {
				t.Errorf("composed logins = %v, want %v", cfg.Secrets.Services, c.want)
			}
			if !slices.Equal(cfg.WithheldLogins, c.withheld) {
				t.Errorf("withheld = %+v, want %+v", cfg.WithheldLogins, c.withheld)
			}
		})
	}
}

// TestPrecedenceDoesNotMakeAWithheldLoginSelectable: only the automatic set
// yields. A project that claims the host *and* names the login under
// `secrets.services` is still refused — that is one service asked for twice,
// which is what the duplicate rule is about, and it is decided by Validate
// against the whole union before applyCatalog withholds anything.
func TestPrecedenceDoesNotMakeAWithheldLoginSelectable(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte(
		"image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.env.secrets]\n  allow:\n    ANTHROPIC_API_KEY: [api.anthropic.com]\n  services: [anthropic]\n",
	), testCatalog(t))
	want := `secrets.services[0]: "anthropic" is already selected by claude-code`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// TestAStaticServiceTheProjectSelectedOutranksALoginToo: the same rule, reached
// the other way. A selected static catalog service is folded into
// `secrets.allow` under its catalogued env name when the config loads, so by
// the time logins are composed it is one of the project's claims — and a
// project that selects a service whose value goes to a login's host keeps that
// host, without having written the host down anywhere itself.
func TestAStaticServiceTheProjectSelectedOutranksALoginToo(t *testing.T) {
	t.Parallel()

	catalog := testCatalog(t)
	catalog.Services["acme-anthropic"] = Service{Static: &StaticService{
		Env:    "ACME_ANTHROPIC_KEY",
		Inject: []Inject{{Domain: "api.anthropic.com", Scheme: SchemeBearer}},
	}}
	cfg, err := Parse([]byte(
		"image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  sources: [.env.secrets]\n  services: [acme-anthropic]\n",
	), catalog)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !slices.Equal(cfg.Secrets.Services, []string{"acme-anthropic"}) {
		t.Errorf("composed services = %v, want the project's selection alone", cfg.Secrets.Services)
	}
	want := []WithheldLogin{{Service: "anthropic", Host: "api.anthropic.com", Claim: "ACME_ANTHROPIC_KEY"}}
	if !slices.Equal(cfg.WithheldLogins, want) {
		t.Errorf("withheld = %+v, want %+v", cfg.WithheldLogins, want)
	}
}

// TestAHarnessLoginIsNotTheProjectsToSelect: the line an operator wrote on
// their Mac — `secrets.services: [anthropic]` for a Claude Code topic — is now
// the harness's own selection, so writing it is refused with the harness
// named. A login another of the topic's harnesses carries is refused the same
// way.
func TestAHarnessLoginIsNotTheProjectsToSelect(t *testing.T) {
	t.Parallel()

	catalog := testCatalog(t)
	for name, c := range map[string]struct{ yaml, want string }{
		"anthropic on a claude-code topic": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  services: [anthropic]\n",
			want: `secrets.services[0]: "anthropic" is already selected by claude-code`,
		},
		"a device-flow login opencode carries": {
			yaml: "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\nsecrets:\n  services: [github, xai]\n",
			want: `secrets.services[1]: "xai" is already selected by opencode`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(c.yaml), catalog)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// TestAHarnessLoginHasToBeAnOAuthEntry: the catalog is the operator's document
// and catalog entries are self-contained, so a service can be static or OAuth
// a static entry. That entry composes no grant, and before this it composed
// nothing else either — the topic booted with no login, no value and no error.
func TestAHarnessLoginHasToBeAnOAuthEntry(t *testing.T) {
	t.Parallel()

	catalog := testCatalog(t)
	catalog.Services["anthropic"] = Service{Static: &StaticService{
		Env: "ANTHROPIC_API_KEY", Inject: []Inject{{Domain: "api.anthropic.com", Scheme: SchemeBearer}},
	}}
	_, err := Parse([]byte("image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"), catalog)
	want := "anthropic is a login claude-code signs in through, so the catalog entry for it has to be an oauth entry"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// TestEveryHarnessLoginIsAGrantableCatalogEntry holds the mapping to the
// shipped catalog it was read off. A login the catalog cannot broker is a
// topic that fails its preparation with "no authoritative source" for a
// service nobody selected — which is how the catalog's own `opencode` entry,
// catalogued but not configured, would behave if it were listed as one.
func TestEveryHarnessLoginIsAGrantableCatalogEntry(t *testing.T) {
	t.Parallel()

	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatalf("default catalog: %v", err)
	}
	for _, h := range shippedHarnesses {
		if len(h.Logins) == 0 {
			t.Errorf("%s logs in through nothing; a harness with no login has none to broker", h.Name)
		}
		for _, login := range h.Logins {
			service, ok := catalog.Services[login]
			if !ok {
				t.Errorf("%s: %q is not in the shipped catalog", h.Name, login)
				continue
			}
			if service.Refused != "" {
				t.Errorf("%s: %q is refused by the shipped catalog: %s", h.Name, login, service.Refused)
				continue
			}
			if service.OAuth == nil || (service.OAuth.Source == nil && service.OAuth.OpenCode == nil) {
				t.Errorf("%s: %q has no OAuth source, so no grant could be composed for it", h.Name, login)
				continue
			}
			// The mapping was read off the seeds: a harness carries a login
			// when one of the login's seeds writes the file that harness
			// reads.
			seeded := h.Name == "opencode" && service.OAuth.OpenCode != nil
			for _, seed := range service.OAuth.Seed {
				if strings.Contains(seed.Path, harnessCredentialDir[h.Name]) {
					seeded = true
				}
			}
			if !seeded {
				t.Errorf("%s: %q seeds none of %s, so it is not a login that harness reads",
					h.Name, login, harnessCredentialDir[h.Name])
			}
		}
	}
}

// TestNoShippedLoginIsMissingFromTheMapping is the converse of the test above,
// and it is the direction the incident this rule exists for actually failed in.
// The other one proves each login the map declares is really that harness's; a
// catalog entry seeding a harness's credential file and named by no harness
// would leave a topic without a login it needs, silently — which is exactly the
// shape of a Claude Code topic that reached Anthropic with no grant.
//
// The sweep has one exemption, excludedLogins, and it is checked rather than
// trusted: the test below holds every name in it to the reason it was excluded
// for.
func TestNoShippedLoginIsMissingFromTheMapping(t *testing.T) {
	t.Parallel()

	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatalf("default catalog: %v", err)
	}
	for name, service := range catalog.Services {
		if service.OAuth == nil || (service.OAuth.Source == nil && service.OAuth.OpenCode == nil) {
			continue
		}
		// A service left out of the login set on purpose, for a reason
		// TestAnExcludedLoginReallyCollidesWithTheCloneHost holds to the
		// catalog. Skipped here so the one documented exemption is not
		// reported as the gap this test exists to find.
		if _, excluded := excludedLogins[name]; excluded {
			continue
		}
		if service.OAuth.OpenCode != nil {
			var mapped bool
			for _, h := range shippedHarnesses {
				if h.Name == "opencode" && slices.Contains(h.Logins, name) {
					mapped = true
				}
			}
			if !mapped {
				t.Errorf("%q seeds native OpenCode credentials but is not a harness login", name)
			}
		}
		for _, seed := range service.OAuth.Seed {
			for harness, dir := range harnessCredentialDir {
				if !strings.Contains(seed.Path, dir) {
					continue
				}
				var mapped bool
				for _, h := range shippedHarnesses {
					if h.Name == harness && slices.Contains(h.Logins, name) {
						mapped = true
					}
				}
				if !mapped {
					t.Errorf("%q seeds %s, which is %s's credential file, but %s does not list it as a login",
						name, seed.Path, harness, harness)
				}
			}
		}
	}
}

// excludedLogins are services a harness does sign in through and that no
// harness carries anyway, with the reason. Test-only, and deliberately not a
// product lookup: nothing in the runtime asks "why is this not a login", and a
// second list the product could fall out of step with is worse than a comment
// beside the one list there is. It exists so the converse test above knows a
// gap it must not report, and so the test below can hold the reason to the
// catalog rather than taking the comment's word for it.
var excludedLogins = map[string]string{
	// Its token, poll and device-code endpoints are on github.com, which the
	// clone secret already claims for every project-backed topic, and the
	// fork's proxy claims a connection by host.
	"github-copilot": "collides with the clone host",
}

// TestAnExcludedLoginReallyCollidesWithTheCloneHost holds the exclusion to the
// reason it was made for. An entry left out of the login set for a collision
// that is not there would be a harness quietly missing a login it needs — the
// incident this whole rule exists to end — so the collision is asserted rather
// than asserted-in-a-comment.
func TestAnExcludedLoginReallyCollidesWithTheCloneHost(t *testing.T) {
	t.Parallel()

	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatalf("default catalog: %v", err)
	}
	for name := range excludedLogins {
		service, ok := catalog.Services[name]
		if !ok || service.OAuth == nil {
			t.Errorf("%q is excluded from the login set and the shipped catalog has no oauth entry for it; the exclusion is about an entry that is not there", name)
			continue
		}
		if !collidesWithTheCloneHost(service.OAuth) {
			t.Errorf("%q is excluded for colliding with %s, and none of its endpoints %v is on that host — either the catalog moved or the exclusion should go",
				name, cloneHost, service.OAuth.Endpoints())
		}
	}
}

// TestNoHarnessLoginCollidesWithTheCloneHost is the guard the copilot exclusion
// exists because nothing had. A login whose flow runs on the host the clone
// secret claims makes every project-backed topic fail its clone in the TLS
// handshake, and it does so at the real-VM seam alone — `make ci` sees nothing.
// The next entry catalogued on github.com is caught here instead.
func TestNoHarnessLoginCollidesWithTheCloneHost(t *testing.T) {
	t.Parallel()

	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatalf("default catalog: %v", err)
	}
	for _, h := range shippedHarnesses {
		for _, login := range h.Logins {
			service, ok := catalog.Services[login]
			if !ok || service.OAuth == nil {
				continue // the mapping tests above own this
			}
			if collidesWithTheCloneHost(service.OAuth) {
				t.Errorf("%s signs in through %q, whose flow runs on %s — the host the clone secret claims for every project-backed topic, which the fork resolves by host. A topic with both fails its clone in the TLS handshake (open problem 33); leave it out of the login set the way github-copilot is",
					h.Name, login, cloneHost)
			}
		}
	}
}

// cloneHost is where every project-backed topic's clone secret registers its
// substitution today. Not a constant the product reads — the clone's host comes
// from the repository URL — but the one host every sandboxed topic in this
// product clones from, which is what makes a grant there a collision for all of
// them rather than for one project.
const cloneHost = "github.com"

// collidesWithTheCloneHost is every host this grant makes the fork's proxy
// claim: the flow's endpoints, the domains it injects into, and its mint
// endpoints. All three are claimed by host, so any of them landing on the
// clone's host is the same TLS collision — the endpoints are only where it
// happens to be true today.
//
// endpointHost's error is dropped because DefaultCatalog validated every one of
// these through the same function at load; a malformed one never reaches here.
func collidesWithTheCloneHost(oauth *OAuthService) bool {
	claimed := make([]string, 0, len(oauth.Inject)+len(oauth.Mint))
	for _, endpoint := range oauth.Endpoints() {
		if host, err := endpointHost(endpoint); err == nil {
			claimed = append(claimed, host)
		}
	}
	for _, in := range oauth.Inject {
		claimed = append(claimed, in.Domain)
	}
	for _, mint := range oauth.Mint {
		claimed = append(claimed, mint.Host)
	}
	for _, host := range claimed {
		if strings.EqualFold(hostWithoutPort(host), cloneHost) {
			return true
		}
	}
	return false
}

// Where each harness keeps the credential document a seed writes, as the
// shipped catalog spells it. Test-only: it is the evidence the mapping was
// read off, not a fact the product acts on. A harness whose directory is not
// here is invisible to both mapping tests, so it stays in step with
// shippedHarnesses.
var harnessCredentialDir = map[string]string{
	"claude-code": "~/.claude/",
	"opencode":    "~/.local/share/opencode/",
}

// TestEveryShippedHarnessNamesItsCredentialDir keeps the two tests above honest:
// they are both driven by harnessCredentialDir, so a harness missing from it
// would be checked in neither direction.
func TestEveryShippedHarnessNamesItsCredentialDir(t *testing.T) {
	t.Parallel()

	for _, h := range shippedHarnesses {
		if harnessCredentialDir[h.Name] == "" {
			t.Errorf("%s has no credential directory here, so neither mapping test sees it", h.Name)
		}
	}
}

// TestAMintedSecretMustBeDeclaredInSecretsAllow: `integrations.secrets` says
// who mints a value; `secrets.allow` says where it may travel and puts the name
// in the guest's environment. One without the other is a value with nowhere to
// go, and the message says which key is missing.
func TestAMintedSecretMustBeDeclaredInSecretsAllow(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte(`
integrations:
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
`), testCatalog(t))
	if err == nil {
		t.Fatal("a minted secret with no secrets.allow entry was accepted")
	}
	for _, want := range []string{"integrations.secrets[0].name", "NPM_TOKEN", "secrets.allow"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// TestAMintedSecretStillOutranksALogin: minting changes where a value comes
// from, not what the project claims. The name stays in `secrets.allow` with its
// hosts, so a minted secret claiming a login's inject host withholds that login
// exactly as a provisioned one does — the fork still resolves one credential
// per host.
func TestAMintedSecretStillOutranksALogin(t *testing.T) {
	t.Parallel()

	cfg, err := Parse([]byte(`
image: ghcr.io/acme/dev:1
harnesses: [claude-code]
secrets:
  allow:
    ACME_ANTHROPIC_KEY: [api.anthropic.com]
integrations:
  secrets:
    - name: ACME_ANTHROPIC_KEY
      gcp:
        serviceAccount: key-minter@identity-home.iam.gserviceaccount.com
`), testCatalog(t))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := []WithheldLogin{{Service: "anthropic", Host: "api.anthropic.com", Claim: "ACME_ANTHROPIC_KEY"}}
	if !slices.Equal(cfg.WithheldLogins, want) {
		t.Errorf("withheld = %+v, want %+v", cfg.WithheldLogins, want)
	}
	if len(cfg.Secrets.Services) != 0 {
		t.Errorf("composed logins = %v, want none: the project claims the host", cfg.Secrets.Services)
	}
}

// TestSourcesReadOnlyByMintedNamesAreRefused: a source file exists to be read,
// and a minted name is never read out of one. Declaring sources whose every
// name is minted leaves an operator with a provisioned file and a topic that
// behaves as if they had not written it.
func TestSourcesReadOnlyByMintedNamesAreRefused(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte(`
secrets:
  sources: [.env.secrets]
  allow:
    NPM_TOKEN: [europe-npm.pkg.dev]
integrations:
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
`), testCatalog(t))
	if err == nil {
		t.Fatal("a source nothing would be read out of was accepted")
	}
	if !strings.Contains(err.Error(), ".env.secrets") {
		t.Errorf("error %q does not name the source", err)
	}
}
