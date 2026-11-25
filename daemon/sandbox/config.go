// Package sandbox reads the two YAML documents a sandboxed topic is composed
// from: the project's `.distributed/sandbox.yaml` and the hub's project layer.
// The hub merges and validates them; composing a VM from the result is the
// node's job.
//
// Every error names the key or the file it came from, because these errors are
// what an operator reads when a topic's preparation fails.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/protocol"
	"github.com/SvenAndBits/distributed-sbx/vault"
	"go.yaml.in/yaml/v4"
)

// BuiltImagePrefix names the images a project Dockerfile build loads into
// the runtime's cache — references no registry serves, and no project may
// declare. The name says where the image came from, and the VM package reads
// it to refuse any pull.
const BuiltImagePrefix = "distributed-build/"

// Config is a project's `.distributed/sandbox.yaml`.
type Config struct {
	// Project is execution identity, supplied separately from the stamped YAML.
	Project          protocol.ProjectDescriptor `yaml:"-"`
	RepositorySource *protocol.RepositorySource `yaml:"-"`
	// Image is the OCI image for the VM — a constant, or an expression the
	// node evaluates over the checkout at preparation, for a project whose
	// image tag is a hash of the files that built it. Absent means the
	// default image, unless Build says otherwise.
	Image Expression `yaml:"image"`

	// Build is a Dockerfile the node builds through host Docker before the
	// VM exists — a weaker trust boundary the operator is warned about.
	// Beside Image it is the fallback: the image is pulled when its registry
	// has it, and built here when the registry answers not-found. Either key
	// requires Harnesses.
	Build *Build `yaml:"build"`

	// Docker declares cache inputs, not the hub-owned managed Docker switch.
	Docker Docker `yaml:"docker,omitempty"`

	// ResolvedImage is the reference the VM actually boots: the evaluated
	// Image, the minted reference of a project build, or the default image.
	// Not a document key — the node fills it at preparation — and it is what
	// everything downstream of evaluation reads, because an Expression is a
	// recipe and a VM boots from a string.
	ResolvedImage string `yaml:"-"`

	// ManagedStorage is the hub's accepted lifecycle setting, never project YAML.
	ManagedStorage         *protocol.SandboxStorageCommand `yaml:"-"`
	ManagedStorageRevision uint64                          `yaml:"-"`

	// GuestRegistries are the registry authorities the operator approved for
	// this topic's guest Docker pulls. Not a document key: the project declares
	// `integrations.registries[].guest`, and whether that declaration is
	// approved is the hub's, so the node fills this in at preparation from the
	// approval rather than from the declaration beside it.
	GuestRegistries []string `yaml:"-"`

	// MintedSecretNames are the `integrations.secrets` names this boot
	// registers, which the node records on the sandbox so a later node knows
	// what it may rotate without guessing. Names only; the values reach the
	// runtime and nothing else. Not a document key, for GuestRegistries' reason:
	// what is declared is the project's and what is approved is the hub's.
	MintedSecretNames []string `yaml:"-"`

	// Harnesses is what the topic's image provides. A custom image
	// must declare what is installed. With a default image the list can narrow
	// the selected version's inventory. Execution uses the resolved profile.
	Harnesses []string `yaml:"harnesses"`

	// CPUs and Memory (MiB) size the VM. Nil means the node's default.
	CPUs   *int `yaml:"cpus"`
	Memory *int `yaml:"memory"`

	Host    Host     `yaml:"host"`
	Setup   []string `yaml:"setup"`
	Network Network  `yaml:"network"`
	Relay   Relay    `yaml:"relay"`
	Env     Env      `yaml:"env"`
	Secrets Secrets  `yaml:"secrets"`

	// Integrations declares candidate identities. Parsing does not grant them
	// or add their network destinations: both require operator approval.
	Integrations vault.Config `yaml:"integrations" json:"integrations"`

	// ServiceSecrets names, for every Secrets.Allow entry a selected catalog
	// service contributed rather than the project writing it, the service it
	// came from. Not a document key — applyCatalog fills it — and read for one
	// thing: a missing value can then name the service that asked for it, which
	// is the only word the operator has to go on when the name is not in their
	// own file.
	ServiceSecrets map[string]string `yaml:"-"`

	// WithheldLogins are the harness logins this project's own secrets took
	// the host of, in the order they would have been composed. Not a document
	// key — applyCatalog fills it — and read for one thing: the node says each
	// one out loud at preparation, because a login that is simply absent is
	// the silence this whole rule exists to end.
	WithheldLogins []WithheldLogin `yaml:"-"`
}

// WithheldLogin is one harness login the project outranked, and by what.
type WithheldLogin struct {
	// Service is the catalog entry that was not composed.
	Service string
	// Host is the inject domain both wanted.
	Host string
	// Claim is the project's declaration that took it: the secrets.allow name,
	// which for a selected static service is the catalogued env var.
	Claim string
}

// Build is the compose-shaped build section: the Dockerfile, the stage to
// stop at, and the ARG values — each a constant or a computed expression.
// Deliberately not the rest of compose's vocabulary: the context is always
// the checkout, and secrets, SSH, extra contexts and platforms are exactly
// what the host-Docker boundary refuses.
type Build struct {
	// Dockerfile is a checkout-relative path. Required.
	Dockerfile string `yaml:"dockerfile"`
	// Target selects a stage, as `docker build --target` does. Optional.
	Target string `yaml:"target"`
	// Args are the build's ARG values by name. An argument lands in the
	// image's history, so it is configuration, never a secret.
	Args map[string]Expression `yaml:"args"`
}

// Docker declares the images to seed into fresh managed Docker working disks.
type Docker struct {
	Cache DockerCache `yaml:"cache"`
}

// DockerCache is a declared image set; no running topic contributes images.
type DockerCache struct {
	Images  []string       `yaml:"images"`
	Compose []CacheCompose `yaml:"compose"`
	Exclude []string       `yaml:"exclude"`
}

// CacheCompose selects images from Compose files, in override order.
type CacheCompose struct {
	File     ComposeFiles `yaml:"file"`
	Profiles []string     `yaml:"profiles"`
	Services []string     `yaml:"services"`
}

// ComposeFiles accepts one file or an ordered list, like Compose's -f flags.
type ComposeFiles []string

func (f *ComposeFiles) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode {
		return f.UnmarshalYAML(node.Alias)
	}
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" {
		*f = ComposeFiles{node.Value}
		return nil
	}
	// Caller validation: file accepts only strings or a list of strings.
	if node.Kind != yaml.SequenceNode {
		return errors.New("compose file: a path or list of paths is required")
	}
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" {
			return errors.New("compose file: each path must be a string")
		}
	}
	var files []string
	if err := node.Decode(&files); err != nil {
		return fmt.Errorf("compose file: %w", err)
	}
	*f = files
	return nil
}

// Host lists what the VM sees of the host checkout.
type Host struct {
	// Expose is an allowlist of checkout-relative paths mounted read-only at
	// /mnt/host. Nothing is exposed by default.
	Expose []string `yaml:"expose"`
}

// Network is the egress policy a project or selected catalog service asks for.
type Network struct {
	// Allow holds exact hostnames, or a leading-dot suffix matching a domain and
	// its subdomains, each with an optional port.
	Allow   []string `yaml:"allow"`
	Silence []string `yaml:"silence"`
}

// Relay declares stable public names for ports in a sandboxed topic.
type Relay struct {
	Leases []RelayLease `yaml:"leases"`
}

type RelayLease struct {
	Port         int      `yaml:"port"`
	Key          string   `yaml:"key"`
	Subdomain    string   `yaml:"subdomain"`
	Address      string   `yaml:"address"`
	Env          []string `yaml:"env"`
	generatedEnv bool     `yaml:"-"`
}

// ServiceNetwork contributes egress only. Silence defaults belong to a project
// checkout, never to the service catalog or node-local allow overlay.
type ServiceNetwork struct {
	Allow []string `yaml:"allow"`
}

// Env is plaintext configuration for the harness process.
type Env struct {
	Vars  map[string]string `yaml:"vars"`
	Files []EnvFile         `yaml:"files"`
}

// EnvFile is one env file read from the host checkout.
type EnvFile struct {
	Path string `yaml:"path"`
	// Optional marks a file that may be absent. Files are required by default.
	Optional bool `yaml:"optional"`
}

// Secrets is the project's own credentials: a whitelist, never a value.
type Secrets struct {
	// Sources are the checkout-relative env files the node reads values from.
	Sources []string `yaml:"sources"`
	// Services names catalog entries; their domains and scheme come from the
	// catalog.
	Services []string `yaml:"services"`
	// Allow maps a project-specific value name to the hosts it may travel to.
	Allow map[string][]string `yaml:"allow"`
}

// harnessSupport is one shipped harness, as sandbox.yaml may declare it, and
// the catalog services a person logs that harness in through.
type harnessSupport struct {
	Name string
	// Binary is the executable the harness runs as, looked up on the guest's
	// PATH.
	Binary string
	// Logins are catalog service names, in the order a topic composes them.
	Logins []string
}

// The sandbox adapters this release ships, not the inventory of any image.
// A test checks that the declarations and protocol agree on their names.
//
// Claude Code's `anthropic` uses its own file authority. OpenCode's separate
// `opencode-anthropic`, `openai` and `xai` use bound native SQLite credentials.
// `github-copilot` uses native SQLite too but is excluded below.
// The catalog's `opencode` entry is deliberately absent: it has no source and
// no seed — "catalogued but not configured" — and a topic that composed it
// would fail its preparation for a grant with no authoritative source. A test
// holds this list to those two facts about the shipped catalog.
//
// This is the one place a harness is mapped to a login. It lives beside the
// shipped-harness list rather than in the catalog because the catalog is the
// operator's document — they merge their own services over it — and which
// program reads which credential file is the release's fact, not theirs.
//
// `github-copilot` is deliberately not opencode's, though opencode signs in
// through it and the catalog entry is complete. Its token, poll and device-code
// endpoints are all on `github.com`, which is also the host the clone secret
// registers its substitution on for every project-backed topic — and the fork's
// proxy claims a connection by host, before any path is looked at. Two claims
// on `github.com`, and the guest's `git clone` dies in the TLS handshake.
//
// This is not new and not caused by selecting logins automatically: a project
// that wrote `secrets.services: [github-copilot]` beside a GitHub clone hit the
// same collision, so leaving it out of the automatic set takes away nothing
// that works today, and an explicit selection stays exactly as selectable as it
// was. The fix is in the fork — resolving a connection per path rather than per
// host, so a grant on `github.com/login/oauth/access_token` and a clone on
// `github.com/owner/repo` are two different things — and it lifts this
// exclusion (open problem 33).
var shippedHarnesses = []harnessSupport{
	{Name: "claude-code", Binary: "claude", Logins: []string{"anthropic"}},
	{Name: "opencode", Binary: "opencode", Logins: []string{"opencode-anthropic", "openai", "xai"}},
}

// HarnessBinary is the executable a shipped harness runs as, or ok=false for a
// name this release does not ship.
func HarnessBinary(name string) (binary string, ok bool) {
	for _, h := range shippedHarnesses {
		if h.Name == name {
			return h.Binary, true
		}
	}
	return "", false
}

// shippedHarnessNames is the shipped list as an operator writes it.
func shippedHarnessNames() []string {
	names := make([]string, len(shippedHarnesses))
	for i, h := range shippedHarnesses {
		names[i] = h.Name
	}
	return names
}

// BaselineImageHarnesses is the inventory of the original combined default
// image (managed contract 2). An empty applied default profile means this
// exact inventory, even when a later release supports additional harnesses.
func BaselineImageHarnesses() []string {
	return []string{"claude-code", "opencode"}
}

// ExecutionHarnesses reads a resolved profile, including a historic stamp
// that encoded implicit default support as an empty list.
func (c *Config) ExecutionHarnesses() []string {
	if len(c.Harnesses) == 0 && !c.HasCustomImage() {
		return BaselineImageHarnesses()
	}
	return c.Harnesses
}

// HasCustomImage reports whether YAML selects its own image or build instead
// of the hub's default image pin.
func (c *Config) HasCustomImage() bool {
	return !c.Image.IsZero() || c.Build != nil
}

// ResolveImageHarnesses applies the selected image inventory to a fresh
// declaration. Applied profiles never go through this resolution.
func (c *Config) ResolveImageHarnesses(available []string) error {
	if err := c.validateHarnesses(); err != nil {
		return err
	}
	return c.resolveImageHarnesses(available)
}

func (c *Config) resolveImageHarnesses(available []string) error {
	if c.HasCustomImage() {
		return nil
	}
	// An empty inventory is not a verified default image and must not be
	// serialized as the historic two-harness profile.
	if len(available) == 0 {
		return errors.New("the selected default image has no verified harnesses")
	}
	shipped := shippedHarnessNames()
	for _, name := range available {
		if !slices.Contains(shipped, name) {
			return fmt.Errorf("the selected default image names an unsupported harness %q", name)
		}
	}
	for i, name := range c.Harnesses {
		if !slices.Contains(available, name) {
			return fmt.Errorf("harnesses[%d]: %q is not carried by the selected default image (%s)",
				i, name, strings.Join(available, ", "))
		}
	}
	// Keep the canonical encoding and runtime hash when the inventory is
	// exactly what an empty stamp already means. Different inventories must
	// travel explicitly so a later Restart cannot expand them.
	if c.Harnesses == nil && !slices.Equal(available, BaselineImageHarnesses()) {
		c.Harnesses = slices.Clone(available)
	}
	return nil
}

// HarnessLogins is the catalog services this topic's harnesses log in through:
// the union over the resolved execution profile, not the shipped adapter list.
//
// Selecting a harness selects its logins. A login belongs to the person and
// the machine — the credential document under the node user's home, brokered
// by the node — not to the project, so no line in sandbox.yaml asks for one
// and none may. Without this a Claude Code topic on a project that had never
// heard of `secrets.services` prepared fine, was denied every request to
// api.anthropic.com, and had the in-guest login write real tokens to the
// guest disk with no broker in the way.
func (c *Config) HarnessLogins() []string {
	wanted := c.ExecutionHarnesses()
	var logins []string
	for _, h := range shippedHarnesses {
		if !slices.Contains(wanted, h.Name) {
			continue
		}
		for _, login := range h.Logins {
			if !slices.Contains(logins, login) {
				logins = append(logins, login)
			}
		}
	}
	return logins
}

// brokeredLogins splits this topic's harness logins into the ones it composes
// and the ones the project outranked, and it is where the precedence between
// the two lives.
//
// **A project's explicit declaration outranks a harness default.** A login is
// not composed for a topic whose own `secrets.allow` already claims that
// login's inject host — written by hand, or folded in from a static catalog
// service the project selected. Three things make that the only workable
// answer, and all three are about the same host:
//
//   - The fork resolves one credential per host. A grant and a project secret
//     both claiming `api.anthropic.com` is not two credentials the runtime
//     picks between; it is a connection with two claims on it — the same limit
//     that took `github.com` down when a login's endpoints met the clone's
//     substitution there (open problem 33).
//   - The harness authenticates with the project's key anyway. Claude Code
//     reads `ANTHROPIC_API_KEY`, so a project that provisions one has already
//     said how its topic signs in, and brokering a login beside it would
//     change that silently.
//   - The project wrote its line; nobody wrote the login. Between a
//     declaration and a default, the declaration wins — and the default is the
//     one that can afford to yield, because a harness login exists to serve a
//     topic that declared nothing.
//
// Only the automatic set yields. A `secrets.services` line naming a login is
// still refused by Validate, which reads the whole union: that is an operator
// asking for one service twice, not a project claiming a host.
//
// Yielding is never silent. Every withheld login comes back on WithheldLogins,
// and the node says it at preparation — an absent login the operator cannot
// see is exactly the failure this rule was written for.
//
// The claim is read against the login's **inject** domains, which is where a
// grant substitutes and so the only place two claims can meet on a request the
// guest makes. Two neighbouring surfaces are deliberately not read. A support
// host is ordinary egress the grant never substitutes toward, so a project
// naming it claims nothing — a test pins that. A flow *endpoint* host is the
// same collision as the inject case and is **not** covered here: no shipped
// login's endpoints are hosts a project would provision a secret for
// (`platform.claude.com`, `auth.openai.com`, `auth.x.ai`), and the one that was
// — Copilot's, on `github.com` — is kept out of the login set entirely. Open
// problem 33 carries that gap; the fork's per-path resolution closes both.
func (c *Config) brokeredLogins(catalog *Catalog) (logins []string, withheld []WithheldLogin) {
	for _, name := range c.HarnessLogins() {
		// Validate resolved the name and held it to an OAuth entry, so this
		// entry and its Inject are here.
		service := catalog.Services[name]
		// The first inject domain some project secret claims, and the first
		// claim on it — first by name, not by map order. Several secrets may
		// name one host, and a preparation that blames a different one each
		// run for the same config is a preparation nobody can compare.
		var found *WithheldLogin
		for _, in := range service.OAuth.Inject {
			for claim, hosts := range c.Secrets.Allow {
				if !slices.ContainsFunc(hosts, func(host string) bool {
					// Host only, read the way the substitution reads it: a
					// `.anthropic.com` suffix claims the domain under it, and a
					// port the project wrote is not part of the claim, because
					// the runtime is handed these hosts with their ports
					// stripped and substitutes toward every connection to them.
					return coversHost(host, in.Domain)
				}) {
					continue
				}
				if found == nil || claim < found.Claim {
					found = &WithheldLogin{Service: name, Host: in.Domain, Claim: claim}
				}
			}
			if found != nil {
				break
			}
		}
		if found == nil {
			logins = append(logins, name)
			continue
		}
		withheld = append(withheld, *found)
	}
	return logins, withheld
}

// harnessesFor names the harnesses of this topic that log in through a
// service, for the messages that have to say whose login it is. The operator
// wrote a harness list or nothing at all, so naming the service alone would
// leave them looking for a line they never wrote.
func (c *Config) harnessesFor(login string) string {
	wanted := c.ExecutionHarnesses()
	var names []string
	for _, h := range shippedHarnesses {
		if slices.Contains(wanted, h.Name) && slices.Contains(h.Logins, login) {
			names = append(names, h.Name)
		}
	}
	return strings.Join(names, " and ")
}

// validateHarnesses checks declarations without assuming a default image pin.
// Knowing a name does not prove the selected default image carries it.
func (c *Config) validateHarnesses() error {
	if len(c.Harnesses) == 0 {
		if c.HasCustomImage() {
			return errors.New("a custom image or build requires harnesses — declare what is installed in it")
		}
		// An absent key means the default image, unnarrowed. An empty list is
		// a different thing written down: a topic that can run nothing and
		// signs in to nothing, which no operator means. The schema says
		// minItems: 1 and nothing enforces the schema at load, so it is said
		// here or not at all.
		if c.Harnesses != nil {
			return errors.New("harnesses: the list is empty — a topic that can run no harness has nothing to start; remove the key for the default image's full set")
		}
		return nil
	}

	shipped := shippedHarnessNames()
	seen := map[string]bool{}
	for i, name := range c.Harnesses {
		if !slices.Contains(shipped, name) {
			return fmt.Errorf("harnesses[%d]: %q is not a harness this release ships (%s)",
				i, name, strings.Join(shipped, ", "))
		}
		if seen[name] {
			return fmt.Errorf("harnesses[%d]: %q is declared twice", i, name)
		}
		seen[name] = true
	}
	return nil
}

// Load reads and validates a project's sandbox.yaml. The catalog is what
// secrets.services is checked against.
func Load(file string, catalog *Catalog) (*Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	cfg, err := Parse(data, catalog)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return cfg, nil
}

// Decode reads a sandbox.yaml document without the catalog-dependent
// validation. Reconnect reconciliation's question is whether a checkout's
// configuration parses — the design's word — and validation belongs to
// preparation, which has the catalog in hand; a host node need not.
func Decode(data []byte) (*Config, error) {
	var cfg Config
	if err := decodeStrict(data, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Parse decodes and validates a sandbox.yaml document. Unknown keys are errors.
func Parse(data []byte, catalog *Catalog) (*Config, error) {
	var cfg Config
	if err := decodeStrict(data, &cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(catalog); err != nil {
		return nil, err
	}
	if err := cfg.applyCatalog(catalog); err != nil {
		return nil, err
	}
	if err := cfg.validateRelay(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// applyCatalog folds what selecting a service means into the config, and then
// refuses the declarations nothing would read.
//
// A static catalog entry names an environment variable and the domains its
// value may travel to — the shape of one `secrets.allow` line — and the value
// itself comes from the project's own `secrets.sources`. Folding it in here is
// what gives it everything a project-declared secret already gets: the
// missing-value failure at preparation naming the file to write, the guest
// placeholder every terminal is handed, the wire substitution toward those
// domains and the egress they open. Before this, every static entry but the
// repo service was parsed, validated, accepted — and then skipped when the VM
// was composed, so `secrets.services: [sentry]` produced no value, no
// placeholder and no error (open problem 4).
//
// The repo service is the one static entry a project does not provision: its
// value is the per-repo PAT the hub delivers for the clone, and composeGrants
// pairs the catalog entry with that token. It is deliberately not folded in —
// a `secrets.sources` value under its name would be a second credential the
// node silently ignores.
func (c *Config) applyCatalog(catalog *Catalog) error {
	for i, name := range c.Secrets.Services {
		// Validate has already resolved every name against this catalog.
		service := catalog.Services[name]
		if service.Static == nil || IsRepoService(name) {
			continue
		}
		env := service.Static.Env
		if _, declared := c.Secrets.Allow[env]; declared {
			return fmt.Errorf("secrets.services[%d]: %q provides %s, which secrets.allow also declares; one name, one source",
				i, name, env)
		}
		if other, taken := c.ServiceSecrets[env]; taken {
			return fmt.Errorf("secrets.services[%d]: %q and %q both provide %s; one name, one source",
				i, name, other, env)
		}
		if c.Secrets.Allow == nil {
			c.Secrets.Allow = map[string][]string{}
		}
		if c.ServiceSecrets == nil {
			c.ServiceSecrets = map[string]string{}
		}
		hosts := make([]string, 0, len(service.Static.Inject))
		for _, in := range service.Static.Inject {
			hosts = append(hosts, in.Domain)
		}
		c.Secrets.Allow[env] = hosts
		c.ServiceSecrets[env] = name
	}

	// Selecting a harness selects its logins, and they go in front: the layer
	// between the catalog's support hosts and the project's own secrets.
	// Validate resolved every one of them against this catalog and refused the
	// project any name among them, so this introduces no duplicate. Folding
	// them into the same list is what gives them everything a selected service
	// already gets — the grant, the broker, the sentinels, the seeds, and the
	// egress to the inject domains and the flow's endpoints — with nothing
	// downstream needing to know where the selection came from.
	//
	// After the loop above and not before it, for two reasons. The
	// `secrets.services[i]` every message there names stays the line the
	// operator wrote rather than one shifted along by a login they did not.
	// And the loop is what folds a selected static service into
	// `secrets.allow`, so by here that map holds every host this project
	// claims for a secret of its own — which is what brokeredLogins reads.
	logins, withheld := c.brokeredLogins(catalog)
	c.WithheldLogins = withheld
	c.Secrets.Services = append(logins, c.Secrets.Services...)

	// Sources nothing reads. Every value in such a file is undeclared, so it is
	// withheld and mentioned in a node log line the operator never sees — the
	// operator provisioned a secret file and got a topic that behaves as if
	// they had not. Decidable from this document alone, so it is said here.
	// Where a minted value may travel is `secrets.allow`'s to say, and an
	// approval pins it, so the declaration carries it from here on.
	for i, s := range c.Integrations.Secrets {
		c.Integrations.Secrets[i].Hosts = slices.Clone(c.Secrets.Allow[s.Name])
	}

	// A minted name is not read out of a source, so it does not save a source
	// from reading nothing.
	provisioned := 0
	minted := c.MintedSecrets()
	for name := range c.Secrets.Allow {
		if !slices.Contains(minted, name) {
			provisioned++
		}
	}
	if len(c.Secrets.Sources) > 0 && provisioned == 0 {
		return fmt.Errorf("secrets.sources: nothing would be read out of %s — no secrets.allow entry the project provisions, and no selected service names a value",
			strings.Join(c.Secrets.Sources, ", "))
	}
	return nil
}

// Validate reports the first rule the config breaks.
func (c *Config) Validate(catalog *Catalog) error {
	if err := c.validateFields(false); err != nil {
		return err
	}
	return c.validateServices(catalog)
}

func (c *Config) validateServices(catalog *Catalog) error {
	if catalog == nil {
		return errors.New("no service catalog to validate secrets.services against")
	}
	logins := c.HarnessLogins()
	for _, name := range logins {
		service, ok := catalog.Services[name]
		if !ok {
			return fmt.Errorf("%s is a login %s signs in through, and the service catalog has no entry for it — restore the entry, or narrow harnesses to the harnesses this topic needs",
				name, c.harnessesFor(name))
		}
		if service.Refused != "" {
			return fmt.Errorf("%s is a login %s signs in through, and it cannot be granted to a sandbox: %s — narrow harnesses to the harnesses this topic needs",
				name, c.harnessesFor(name), service.Refused)
		}
		if service.OAuth == nil {
			return fmt.Errorf("%s is a login %s signs in through, so the catalog entry for it has to be an oauth entry — this catalog makes it a static one, which composes no grant",
				name, c.harnessesFor(name))
		}
	}
	for i, name := range c.Secrets.Services {
		service, ok := catalog.Services[name]
		if !ok {
			return fmt.Errorf("secrets.services[%d]: %q is not in the service catalog", i, name)
		}
		if slices.Contains(logins, name) {
			return fmt.Errorf("secrets.services[%d]: %q is already selected by %s — a harness selects its own logins, so remove the line",
				i, name, c.harnessesFor(name))
		}
		if service.Refused != "" {
			return fmt.Errorf("secrets.services[%d]: %q cannot be granted to a sandbox: %s", i, name, service.Refused)
		}
	}
	return nil
}

// validateFields checks declarations without needing an operator's service catalog.
func (c *Config) validateFields(partial bool) error {
	if err := c.Docker.Cache.validate(); err != nil {
		return err
	}
	if err := c.Integrations.Validate(); err != nil {
		return fmt.Errorf("integrations: %w", err)
	}
	if !c.Image.IsZero() {
		if err := c.Image.Validate(); err != nil {
			return fmt.Errorf("image: %w", err)
		}
		// A constant reference is checked now, where the operator reads config
		// errors; a computed one is checked again on its evaluated value at
		// preparation, by checkImageRef's other caller.
		if ref := c.Image.Const(); ref != "" {
			if err := checkImageRef(ref); err != nil {
				return fmt.Errorf("image: %w", err)
			}
		}
	}
	if c.Build != nil {
		if !partial && strings.TrimSpace(c.Build.Dockerfile) == "" {
			return errors.New("build.dockerfile: the path is missing — a build is a Dockerfile")
		}
		if strings.TrimSpace(c.Build.Dockerfile) != c.Build.Dockerfile {
			return fmt.Errorf("build.dockerfile: %q has surrounding whitespace", c.Build.Dockerfile)
		}
		if c.Build.Dockerfile != "" {
			if err := checkRelPath(c.Build.Dockerfile); err != nil {
				return fmt.Errorf("build.dockerfile: %w", err)
			}
		}
		if c.Build.Target != "" && !stageName.MatchString(c.Build.Target) {
			return fmt.Errorf("build.target: %q is not a stage name", c.Build.Target)
		}
		for name, value := range c.Build.Args {
			if !argName.MatchString(name) {
				return fmt.Errorf("build.args: %q is not a valid ARG name", name)
			}
			if err := value.Validate(); err != nil {
				return fmt.Errorf("build.args[%s]: %w", name, err)
			}
		}
	}
	if !partial || len(c.Harnesses) > 0 {
		if err := c.validateHarnesses(); err != nil {
			return err
		}
	}
	if c.CPUs != nil && *c.CPUs <= 0 {
		return fmt.Errorf("cpus: must be positive, got %d", *c.CPUs)
	}
	if c.Memory != nil && *c.Memory <= 0 {
		return fmt.Errorf("memory: must be positive (MiB), got %d", *c.Memory)
	}

	for i, p := range c.Host.Expose {
		if err := checkRelPath(p); err != nil {
			return fmt.Errorf("host.expose[%d]: %w", i, err)
		}
	}
	for i, cmd := range c.Setup {
		if strings.TrimSpace(cmd) == "" {
			return fmt.Errorf("setup[%d]: command is empty", i)
		}
	}
	for i, h := range c.Network.Allow {
		if err := checkHost(h); err != nil {
			return fmt.Errorf("network.allow[%d]: %w", i, err)
		}
	}
	for i, h := range c.Network.Silence {
		if err := checkHost(h); err != nil {
			return fmt.Errorf("network.silence[%d]: %w", i, err)
		}
	}
	if err := c.validateRelay(); err != nil {
		return err
	}

	for name := range c.Env.Vars {
		if !envName.MatchString(name) {
			return fmt.Errorf("env.vars: %q is not a valid environment variable name", name)
		}
	}
	for i, f := range c.Env.Files {
		if err := checkRelPath(f.Path); err != nil {
			return fmt.Errorf("env.files[%d].path: %w", i, err)
		}
	}

	for i, s := range c.Secrets.Sources {
		if err := checkRelPath(s); err != nil {
			return fmt.Errorf("secrets.sources[%d]: %w", i, err)
		}
	}
	selected := make(map[string]struct{}, len(c.Secrets.Services))
	for i, name := range c.Secrets.Services {
		if _, again := selected[name]; again {
			return fmt.Errorf("secrets.services[%d]: %q is listed twice; a service is granted once", i, name)
		}
		selected[name] = struct{}{}
	}
	for name, hosts := range c.Secrets.Allow {
		if !envName.MatchString(name) {
			return fmt.Errorf("secrets.allow: %q is not a valid environment variable name", name)
		}
		if len(hosts) == 0 {
			return fmt.Errorf("secrets.allow[%s]: no hosts, so the value could travel nowhere", name)
		}
		for i, h := range hosts {
			if err := checkHost(h); err != nil {
				return fmt.Errorf("secrets.allow[%s][%d]: %w", name, i, err)
			}
		}
	}

	for i, s := range c.Integrations.Secrets {
		// A minted value travels to the hosts `secrets.allow` gives its name, and
		// that map is also what puts the name in the guest's environment. A
		// declaration with no entry there is a value with nowhere to go.
		//
		// Read before applyCatalog folds a selected static service in, so a
		// catalogued name is not mintable: that service's value is the one the
		// catalog says the project provisions, and minting it would replace a
		// contract the operator never wrote.
		if _, declared := c.Secrets.Allow[s.Name]; !declared && !partial {
			return fmt.Errorf("integrations.secrets[%d].name: %q is not in secrets.allow, so the injected value could travel nowhere", i, s.Name)
		}
	}

	return c.checkRoles()
}

// validateRelay checks names before the node reports declarations to the hub.
// A numeric non-loopback address can only be proved guest-local when the guest
// listener is sampled; the relay's ownership check makes that final decision.
func (c *Config) validateRelay() error {
	ports := map[int]int{}
	keys := map[string]int{}
	subdomains := map[string]int{}
	names := map[string]string{}
	for i := range c.Relay.Leases {
		lease := &c.Relay.Leases[i]
		at := fmt.Sprintf("relay.leases[%d]", i)
		if lease.Port < 1 || lease.Port > 65535 {
			return fmt.Errorf("%s.port: must be between 1 and 65535, got %d", at, lease.Port)
		}
		if previous, ok := ports[lease.Port]; ok {
			return fmt.Errorf("%s.port: %d is already declared by relay.leases[%d]", at, lease.Port, previous)
		}
		ports[lease.Port] = i
		if !relayLabel.MatchString(lease.Key) {
			return fmt.Errorf("%s.key: %q is not a lowercase DNS label (1–63 characters)", at, lease.Key)
		}
		if previous, ok := keys[lease.Key]; ok {
			return fmt.Errorf("%s.key: %q is already declared by relay.leases[%d]", at, lease.Key, previous)
		}
		keys[lease.Key] = i
		if lease.Subdomain == "" {
			lease.Subdomain = lease.Key
		}
		if !relayLabel.MatchString(lease.Subdomain) {
			return fmt.Errorf("%s.subdomain: %q is not a lowercase DNS label (1–63 characters)", at, lease.Subdomain)
		}
		if previous, ok := subdomains[lease.Subdomain]; ok {
			return fmt.Errorf("%s.subdomain: %q is already declared by relay.leases[%d]", at, lease.Subdomain, previous)
		}
		subdomains[lease.Subdomain] = i
		if lease.Address != "" {
			ip, err := netip.ParseAddr(lease.Address)
			if err != nil || ip.Zone() != "" || (!ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsGlobalUnicast()) {
				return fmt.Errorf("%s.address: %q must be a loopback, wildcard or guest-local IP address", at, lease.Address)
			}
		}
		if len(lease.Env) == 0 {
			lease.Env = []string{"DISTRIBUTED_RELAY_" + strings.ToUpper(strings.ReplaceAll(lease.Key, "-", "_"))}
			lease.generatedEnv = true
		} else {
			for j, name := range lease.Env {
				if !envName.MatchString(name) {
					return fmt.Errorf("%s.env[%d]: %q is not a valid environment variable name", at, j, name)
				}
				// Defend the guest wrapper and its trust bundle from a URL
				// overwriting a name they own. Only the generated relay name
				// is allowed in DISTRIBUTED_'s namespace.
				if reservedRelayEnv(name) && (!lease.generatedEnv || len(lease.Env) != 1 || name != "DISTRIBUTED_RELAY_"+strings.ToUpper(strings.ReplaceAll(lease.Key, "-", "_"))) {
					return fmt.Errorf("%s.env[%d]: %q is reserved for the guest", at, j, name)
				}
			}
		}
		for j, name := range lease.Env {
			field := fmt.Sprintf("%s.env[%d]", at, j)
			if previous, ok := names[name]; ok {
				return fmt.Errorf("%s: %q is already declared by %s", field, name, previous)
			}
			names[name] = field
			if _, ok := c.Env.Vars[name]; ok {
				return fmt.Errorf("%s: %q is also in env.vars", field, name)
			}
			for _, secret := range c.Integrations.Secrets {
				if secret.Name == name {
					return fmt.Errorf("%s: %q is also a minted secret name", field, name)
				}
			}
			if _, ok := c.Secrets.Allow[name]; ok {
				return fmt.Errorf("%s: %q is also in secrets.allow", field, name)
			}
		}
	}
	return nil
}

func reservedRelayEnv(name string) bool {
	if strings.HasPrefix(name, "DISTRIBUTED_") {
		return true
	}
	switch name {
	case "TERM", "COLORTERM", "GH_TOKEN", "GITLAB_TOKEN", "GITLAB_HOST", "GITLAB_SUBFOLDER", "GLAB_GIT_PROTOCOL", "GLAB_SEND_TELEMETRY", "SSH_AUTH_SOCK", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "BROWSER", "GH_BROWSER", "npm_config_browser":
		return true
	}
	return false
}

// KeepMintedSecrets narrows this config to the injections the operator selected
// for one topic, which is known only once the node has asked the hub. A name
// the project declares and nobody selected leaves the document entirely: it is
// not in `secrets.allow` any more, so the boot registers no secret for it, the
// guest's environment has no variable for it, its hosts open no egress on its
// behalf, and it claims no harness login. That last one is why the logins are
// worked out again here — `brokeredLogins` reads `secrets.allow`, and a claim
// made by a value this topic will never hold is not a claim.
//
// It is the selection applied to the document, not a validation: a selected
// name that cannot be minted is the node's to fail on, with the name.
func (c *Config) KeepMintedSecrets(selected []string, catalog *Catalog) {
	kept := make([]vault.Secret, 0, len(c.Integrations.Secrets))
	for _, secret := range c.Integrations.Secrets {
		if slices.Contains(selected, secret.Name) {
			kept = append(kept, secret)
			continue
		}
		delete(c.Secrets.Allow, secret.Name)
	}
	if len(kept) == len(c.Integrations.Secrets) {
		return // Every declared injection is selected; nothing to take out.
	}
	c.Integrations.Secrets = kept
	// The logins this project took with a secret it will not hold are the
	// harness's again. Recomputed rather than adjusted: withholding is decided
	// by the whole of `secrets.allow`, and that map just changed. Narrowing can
	// only free a login, never take one, so the set can only grow — and the
	// ones that are new go in front in one append, the order applyCatalog put
	// the first set in.
	logins, withheld := c.brokeredLogins(catalog)
	c.WithheldLogins = withheld
	freed := make([]string, 0, len(logins))
	for _, login := range logins {
		if !slices.Contains(c.Secrets.Services, login) {
			freed = append(freed, login)
		}
	}
	c.Secrets.Services = append(freed, c.Secrets.Services...)
}

// RestoreExecutionWarnings recovers the catalog-derived login warning omitted
// from canonical YAML. This is execution metadata, not schema validation or a
// second config layer; the hub already composed the declaration on the wire.
func (c *Config) RestoreExecutionWarnings(catalog *Catalog) {
	_, c.WithheldLogins = c.brokeredLogins(catalog)
}

// MintedSecrets names the `secrets.allow` entries whose value the hub mints by
// impersonating an approved identity, sorted. They are the names LoadSecrets
// leaves out and the node fills in from the hub before a boot.
func (c *Config) MintedSecrets() []string {
	names := make([]string, 0, len(c.Integrations.Secrets))
	for _, s := range c.Integrations.Secrets {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	return names
}

// checkRoles enforces the one-file-one-role rules: a file is an env file or a
// secrets source, never both, and a secrets source is never re-exposed to the
// VM through host.expose.
func (c *Config) checkRoles() error {
	sources := make(map[string]struct{}, len(c.Secrets.Sources))
	for _, s := range c.Secrets.Sources {
		sources[path.Clean(s)] = struct{}{}
	}
	for i, f := range c.Env.Files {
		if _, ok := sources[path.Clean(f.Path)]; ok {
			return fmt.Errorf("env.files[%d].path: %s is also a secrets source; one file, one role", i, f.Path)
		}
	}
	for i, p := range c.Host.Expose {
		if _, ok := sources[path.Clean(p)]; ok {
			return fmt.Errorf("host.expose[%d]: %s is a secrets source and must not be exposed to the VM", i, p)
		}
	}
	return nil
}

var (
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	relayLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	// A Dockerfile ARG name, which is the environment-variable shape.
	argName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// A build stage name as BuildKit accepts one.
	stageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// checkImageRef holds an image reference — written as a constant, or just
// evaluated from an expression — to the two rules a reference must clear
// before anything pulls it. Both callers share it so the constant and the
// computed path cannot drift apart.
func checkImageRef(ref string) error {
	if strings.TrimSpace(ref) != ref || ref == "" {
		return fmt.Errorf("%q is empty or has surrounding whitespace", ref)
	}
	if strings.HasPrefix(ref, BuiltImagePrefix) {
		// The node mints these for its own builds and boots them without a
		// pull; a project naming one would boot another topic's build off
		// the same machine.
		return fmt.Errorf("%q is a reference the node mints for its own builds — declare a build instead", ref)
	}
	return nil
}

// EvaluateComputed resolves the config's computed values over the checkout:
// the image reference and every build argument, as plain strings. The refusal
// threaded into $hashFiles keeps the files this config itself withholds from
// the build context — env files and secrets sources — out of a digest that
// lands in an image tag or an image's history.
//
// It does not touch ResolvedImage: which reference boots is a decision (pull,
// build, default) that belongs to the caller.
func (c *Config) EvaluateComputed(ctx context.Context, checkout string) (image string, args map[string]string, err error) {
	withheld := make(map[string]string, len(c.Env.Files)+len(c.Secrets.Sources))
	for _, f := range c.Env.Files {
		withheld[path.Clean(f.Path)] = "an env file"
	}
	for _, s := range c.Secrets.Sources {
		withheld[path.Clean(s)] = "a secrets source"
	}
	refuse := func(rel string) error {
		if role, ok := withheld[path.Clean(rel)]; ok {
			return fmt.Errorf("it is %s, which never feeds a build value", role)
		}
		return nil
	}

	if !c.Image.IsZero() {
		image, err = c.Image.Evaluate(ctx, checkout, refuse)
		if err != nil {
			return "", nil, fmt.Errorf("image: %w", err)
		}
		if err := checkImageRef(image); err != nil {
			return "", nil, fmt.Errorf("image: evaluated to %w", err)
		}
	}
	if c.Build != nil && len(c.Build.Args) > 0 {
		args = make(map[string]string, len(c.Build.Args))
		for name, value := range c.Build.Args {
			resolved, err := value.Evaluate(ctx, checkout, refuse)
			if err != nil {
				return "", nil, fmt.Errorf("build.args[%s]: %w", name, err)
			}
			args[name] = resolved
		}
	}
	return image, args, nil
}

// checkRelPath accepts a path inside the host checkout: relative, and not
// escaping it.
func checkRelPath(p string) error {
	// ASCII whitespace, not strings.TrimSpace's Unicode set: the schema an
	// operator's editor reads spells this as a character class, and a class
	// naming every Unicode space is not something both RE2 and a browser's
	// regex engine read alike. A path of U+00A0 is a strange filename, not an
	// empty one, and both sides now accept it.
	if strings.Trim(p, " \t\n\v\f\r") == "" {
		return errors.New("path is empty")
	}
	if filepath.IsAbs(p) {
		return fmt.Errorf("%s is absolute; paths are relative to the checkout", p)
	}
	if strings.HasPrefix(p, "~") {
		return fmt.Errorf("%s starts at a home directory; paths are relative to the checkout", p)
	}
	// Any `..` segment, not only one that escapes after resolution. `a/../b`
	// stays inside and is still refused: the schema an operator's editor reads
	// refuses it — a regular expression cannot resolve a path — and a rule the
	// editor and the node disagree about is worse than either rule alone. It
	// costs a project nothing: the path it resolves to can always be written
	// out.
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." {
			return fmt.Errorf("%s has a .. segment; paths are relative to the checkout and stay inside it", p)
		}
	}
	return nil
}

// checkHost accepts an exact hostname or a leading-dot domain suffix, each with
// an optional ":port". Configurable destinations cannot be IP literals because
// HTTPS substitution and allow rules are bound to authenticated hostnames.
// The shared validator owns the reason; callers own the configuration field path.
func checkHost(entry string) error {
	return vault.ValidateDestination(entry) //nolint:wrapcheck // callers add the field path to the shared diagnostic
}

// SplitHost separates an allowlist entry into the host it names and the port it
// asks for, with an empty port when it asks for none.
//
// Only digits after the last colon are a port. Anything else — a scheme's "//",
// a path — is left in the host, so the operator is told the entry is not a
// hostname rather than being told about a port they did not write. Exported
// because whatever compiles the allowlist into a firewall has to read an entry
// the same way this file validates it, and two readings of one rule is one rule
// somebody will change in one place.
func SplitHost(entry string) (host, port string) {
	return vault.SplitDestination(entry)
}

// decodeStrict decodes YAML and rejects any key the target does not have. An
// empty document decodes to the zero value: presence of sandbox.yaml is the
// opt-in, and a project that needs none of the knobs writes none of them.
func decodeStrict(data []byte, into any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(into); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("parse: %w", err)
	}
	return nil
}
