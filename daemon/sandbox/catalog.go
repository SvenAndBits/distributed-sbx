package sandbox

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

//go:embed services.default.yaml
var defaultServices []byte

// RepoService names the catalog's repo service — git and gh. It is the one
// static entry whose value is not read from a project secrets source: the
// per-repo PAT the hub delivers for the clone doubles as the granted value, so
// the node pairs this entry with that token and nothing else in Go names the
// service. Everything else about it — the env var, the inject domains — stays
// data in the catalog.
const RepoService = "github"

// ClaudeDesktopService names the catalog's network-only entry for the
// destinations Claude Desktop's own Claude Code reaches. A topic's Claude
// Desktop switch opens its hosts; a project cannot select it.
const ClaudeDesktopService = "claude-desktop"

// ClaudeDesktopHosts is the network allowlist of the Claude Desktop entry.
func (c *Catalog) ClaudeDesktopHosts() ([]string, error) {
	// Configuration integrity: a node without its loaded catalog has no
	// hosts to open.
	if c == nil {
		return nil, errors.New("sandbox service catalog is not configured")
	}
	service, ok := c.Services[ClaudeDesktopService]
	// Configuration integrity: a switch that is on must open hosts, not boot
	// a guest whose Claude Desktop session is denied without a reason.
	if !ok || len(service.Network.Allow) == 0 {
		return nil, fmt.Errorf("the service catalog has no %s entry with network.allow hosts", ClaudeDesktopService)
	}
	return slices.Clone(service.Network.Allow), nil
}

// ForProject synthesizes the selected GitLab deployment's repository service
// before YAML validation. The shared catalog and GitHub declarations are unchanged.
func (c *Catalog) ForProject(project projectidentity.Descriptor) (*Catalog, error) {
	// Configuration integrity: selection cannot create a substitute catalog when
	// the node or hub has not loaded its configured service definitions.
	if c == nil {
		return nil, errors.New("sandbox service catalog is not configured")
	}
	if err := project.Validate(); err != nil {
		return nil, fmt.Errorf("select project service catalog: %w", err)
	}
	selected := &Catalog{Services: make(map[string]Service, len(c.Services)+1)}
	maps.Copy(selected.Services, c.Services)
	// Caller validation: gitlab has authority only when a GitLab deployment was selected.
	delete(selected.Services, "gitlab")
	if project.Provider == projectidentity.GitLab {
		u, _ := url.Parse(project.Instance)
		selected.Services["gitlab"] = Service{Static: &StaticService{
			Env: "GITLAB_TOKEN", Inject: []Inject{{Domain: u.Hostname()}},
		}}
	}
	return selected, nil
}

// IsRepoService identifies PAT-backed repository services, never secrets.sources values.
func IsRepoService(name string) bool { return name == RepoService || name == "gitlab" }

// Catalog is what well-known services look like: one place that knows the
// domains, the scheme and the auth flow, so no project repeats them and nothing
// about them is hardcoded in Go.
type Catalog struct {
	Services map[string]Service `yaml:"services"`
}

// Service is one catalog entry. Exactly one of Static, OAuth and Refused is
// set, or none of them on a network-only entry that carries only Network.
type Service struct {
	// Network permits ordinary egress needed to use the selected service. It
	// never authorizes credential injection; only Inject does that.
	Network ServiceNetwork `yaml:"network"`
	Static  *StaticService `yaml:"static"`
	OAuth   *OAuthService  `yaml:"oauth"`
	// Refused is why this service's credential cannot be brokered, and it is
	// the whole entry: a refused service has no network, no static value and no
	// grant, because there is nothing about it a VM may be given. A project
	// that names one in `secrets.services` fails its config check with this
	// sentence, so the answer arrives once, named, at the same seam an unknown
	// service is refused at — rather than as a credential that silently never
	// works inside a guest.
	Refused string `yaml:"refused"`
}

// StaticService is a value substituted toward its domains.
type StaticService struct {
	// Env is the value's name in the project's secrets sources.
	Env    string   `yaml:"env"`
	Inject []Inject `yaml:"inject"`
}

// OAuthService is a grant the runtime's proxy manages: it refreshes host-side
// at the token endpoint and the VM only ever holds sentinels.
type OAuthService struct {
	// OpenCode declares native SQLite authority and sentinel seeding together.
	// Database discovery and topic account binding happen on the node.
	OpenCode      *OpenCodeCredential `yaml:"opencode"`
	TokenEndpoint string              `yaml:"tokenEndpoint"`
	// Flow is how the grant is first obtained. Empty means FlowCode — the
	// authorization-code exchange, which is what every entry was before device
	// flows existed. FlowDevice adds the RFC 8628 pair of endpoints in Device.
	Flow   string      `yaml:"flow"`
	Device *DeviceFlow `yaml:"device"`
	Inject []Inject    `yaml:"inject"`
	Fields Fields      `yaml:"fields"`
	// OmitTokenResponseFields names extra top-level token response fields the
	// runtime removes instead of storing or delivering them.
	OmitTokenResponseFields []string `yaml:"omitTokenResponseFields"`
	// Mint names endpoints whose response hands the guest a secret that is
	// not this grant's tokens: Claude Code's `setup-token` flow POSTs the
	// access token to api.anthropic.com and is answered with a brand-new,
	// long-lived API key. The response scrubber only redacts material it
	// already knows, so without an entry here that key reaches the guest in
	// the clear and stays there.
	Mint []MintEndpoint `yaml:"mint"`
	// TokenShape says what the sentinels standing in for this service's tokens
	// have to look like. Empty means TokenShapeOpaque: a random string, which
	// is what a client that only ever forwards the token needs. TokenShapeJWT
	// mints a sentinel carrying the real token's header and payload verbatim
	// with a bogus signature, for a client that decodes the access token to
	// read its own account id or expiry out of the claims — behind an opaque
	// sentinel such a client fails before it makes a single request.
	TokenShape string `yaml:"tokenShape"`
	// Source maps this grant to the node's authoritative credential storage.
	Source *GrantFile `yaml:"source"`
	// Seed are the sentinel-bearing credential files written into the VM at
	// birth.
	Seed []Seed `yaml:"seed"`
}

type OpenCodeCredential struct {
	Integration string   `yaml:"integration"`
	Method      string   `yaml:"method"`
	Methods     []string `yaml:"methods"`
	Carry       []string `yaml:"carry"`
}

// DeviceFlow is the endpoint pair an RFC 8628 device-code grant is obtained
// through, and it is required exactly when Flow is FlowDevice.
//
// CodeEndpoint carries no secret — it answers with a user code and a device
// code — so the proxy forwards requests to it unmodified. PollEndpoint does:
// the guest polls it until the person finishes authorizing, and the answer
// that ends the wait is a token response. It is often the very same URL as the
// token endpoint, which is why it is allowed to be.
type DeviceFlow struct {
	CodeEndpoint string `yaml:"codeEndpoint"`
	PollEndpoint string `yaml:"pollEndpoint"`
	// PollSecrets names extra secret fields a poll response carries beside the
	// tokens — OpenAI answers with an `authorization_code` and a
	// `code_verifier` that are then exchanged at the token endpoint. The
	// runtime replaces them with sentinels for that connection only, so the
	// exchange has to happen on the same connection as the poll.
	PollSecrets []string `yaml:"pollSecrets"`
}

// MintEndpoint is one exact endpoint whose response mints a new secret. The
// runtime asks the node's broker to store the value and hands the guest the
// sentinel the broker names; later requests carrying that sentinel have the
// real value substituted back, so the secret never rests inside the VM.
type MintEndpoint struct {
	// Host is the bare hostname the request is addressed to, matched against
	// the TLS SNI. It has to be a host this grant otherwise names — an inject
	// domain, or the token endpoint's own host. The connection loads the grant
	// for a mint endpoint's own host and port, so this is not what makes the
	// endpoint reachable: it keeps a grant's hosts to the ones it declares,
	// rather than letting one entry quietly extend it to a host nothing else
	// in it mentions.
	Host string `yaml:"host"`
	// Path is the exact request path, with no query string of its own: the
	// request's query is dropped before the comparison, so a configured one
	// could never match.
	Path string `yaml:"path"`
	// Field is the top-level JSON response field carrying the new secret.
	Field string `yaml:"field"`
	// Port is the TCP port the endpoint is reached on. Absent is 443 — the
	// other endpoints carry their port in their URL, and this one is a host and
	// a path, so it says its port here. A pointer so an operator who writes
	// `port: 0` is told it is not a port, rather than having it silently read
	// as 443: the schema refuses that value and this has to agree with it.
	Port *int `yaml:"port"`
}

// The flows a grant may be obtained through.
const (
	FlowCode   = "code"
	FlowDevice = "device"
)

// The shapes a sentinel may be minted in.
const (
	TokenShapeOpaque = "opaque"
	TokenShapeJWT    = "jwt"
)

// GrantFlow is the flow this entry declares, with the default applied.
func (o OAuthService) GrantFlow() string {
	if o.Flow == "" {
		return FlowCode
	}
	return o.Flow
}

// SentinelShape is the sentinel shape this entry declares, with the default
// applied.
func (o OAuthService) SentinelShape() string {
	if o.TokenShape == "" {
		return TokenShapeOpaque
	}
	return o.TokenShape
}

// NoRefresh reports whether this provider issues no refresh grant at all. It is
// spelled as one field name standing in both roles rather than as a flag,
// because that is exactly what such a provider's token response looks like and
// what the runtime is configured with: GitHub Copilot returns one
// `access_token` and nothing to refresh it with, so the access and refresh
// fields name the same key and every rotation is a fresh device login. A
// container seeded for one of these gets a zero expiry — see OAuthGrant.
func (o OAuthService) NoRefresh() bool { return o.Fields.Access == o.Fields.Refresh }

// Endpoints are every URL of this grant's flow, in a fixed order: the token
// endpoint always, then the device pair when there is one. The firewall opens
// each one's host, because a flow whose poll endpoint is unreachable is a login
// that hangs with nothing to say why.
func (o OAuthService) Endpoints() []string {
	endpoints := []string{o.TokenEndpoint}
	if o.Device != nil {
		endpoints = append(endpoints, o.Device.CodeEndpoint, o.Device.PollEndpoint)
	}
	return endpoints
}

// Inject is one domain a secret may travel to, and how it is carried. An empty
// Scheme means the value is substituted wherever it appears; SchemeBearer means
// it rides an Authorization header.
type Inject struct {
	Domain string `yaml:"domain"`
	Scheme string `yaml:"scheme"`
}

// SchemeBearer is the one scheme there is. A misspelling of it would otherwise
// be found by a request failing inside a VM, with no config to point at.
const SchemeBearer = "bearer"

// Fields maps the token endpoint's response fields onto the grant.
type Fields struct {
	Access  string `yaml:"access"`
	Refresh string `yaml:"refresh"`
}

// GrantFile maps an OAuth grant to an object and token keys in a JSON file.
type GrantFile struct {
	// Native selects the platform authority; Path remains the Linux file mapping.
	Native  string `yaml:"native"`
	Path    string `yaml:"path"`
	Object  string `yaml:"object"`
	Access  string `yaml:"access"`
	Refresh string `yaml:"refresh"`
	Expires string `yaml:"expires"`
	// Scopes names the field the object holds the login's granted scopes in,
	// as a JSON array of strings. It is written on a source only, and only
	// when a login inside a sandbox creates the document: the commit that ends
	// that login carries the token endpoint's `scope`, and a Claude Code
	// credential object without its scopes reads as not logged in. A seed has
	// no use for it — the scopes reach a guest through `carry`, which names
	// this same field and is meant to.
	Scopes string `yaml:"scopes"`
	// Carry names the host object's other fields that may be copied into the
	// guest's seeded object — the rest of the login the harness wrote, so a
	// harness reads its scopes and its subscription rather than two sentinels
	// and a date. Anthropic's are `scopes`, `subscriptionType`, `rateLimitTier`
	// and `refreshTokenExpiresAt`.
	//
	// It is an allowlist because the alternative is not: copying everything the
	// object holds puts whatever a provider decides to write there — an API key,
	// a session cookie, a device secret — on the guest's disk, and nothing on
	// the node can tell such a value from an account fact. A field nobody named
	// stays on the node. Empty is a grant that carries nothing, which is the
	// right answer for a container whose file holds only the mapped keys.
	//
	// Only the source's list is read; a seed has no list of its own, because
	// what may leave the node is a property of the document it leaves, not of
	// the container it lands in. The names are held apart from the mapped keys
	// at load: a `carry` entry that named one would be the seed writing a
	// sentinel over itself, or a real token where a sentinel belongs.
	Carry []string `yaml:"carry"`
}

// Seed is a sentinel-bearing credential file written into the VM. One OAuth
// service may have several: two harnesses that both speak to a provider keep
// their credentials in their own containers, in their own shapes.
type Seed struct {
	Path    string `yaml:"path"`
	Object  string `yaml:"object"`
	Access  string `yaml:"access"`
	Refresh string `yaml:"refresh"`
	// Expires names the field this container holds the grant's expiry in,
	// written as a millisecond epoch integer. A harness that reads an expiry
	// refreshes on it; one seeded without it treats the sentinel as good
	// forever and only discovers otherwise on a 401. Empty is a container that
	// keeps no expiry.
	Expires string `yaml:"expires"`
	// Fields are constants merged verbatim into the seeded object — the
	// discriminators a container needs to parse what it reads back, such as
	// opencode's `type: oauth`. Not secrets and not mapped from anything: what
	// the catalog writes here is what the guest file says.
	Fields map[string]string `yaml:"fields"`
}

// OAuthGrant is one topic's runtime configuration and non-secret placeholders,
// for one service. A topic selecting several OAuth services carries one of
// these per service — its own sentinels, its own broker grant id, its own
// inject hosts and its own seeds.
type OAuthGrant struct {
	// CredentialID is the stable native guest row identity; no host value.
	CredentialID string
	MethodID     string
	Service      string
	// ID is what the runtime names this grant to the broker with. It carries
	// the topic as well as the service, because the broker socket is the
	// node's — one listener for every VM on the machine — while the sentinels
	// it now reports back are the topic's. A grant id that were the service
	// alone would leave the broker asked "which sentinels" with no way to tell
	// two topics of the same provider apart.
	ID              string
	BrokerSocket    string
	OAuth           OAuthService
	AccessSentinel  string
	RefreshSentinel string
	// ExpiresAt is the host document's expiry for this grant, in milliseconds
	// since the epoch, copied into every seed that names an expiry field. Zero
	// when the catalog maps no expiry or the host document carries none — which
	// is the honest answer for a container that wants a number: an expiry in
	// the past, so the harness asks the broker rather than trusting a sentinel
	// it cannot date.
	ExpiresAt uint64
	// HostFields is the part of the host document's grant object the catalog's
	// `source.carry` names, copied verbatim into every seeded guest object. The
	// guest sees the login the harness itself wrote, minus the secrets:
	// `scopes`, `subscriptionType`, `rateLimitTier` and `refreshTokenExpiresAt`
	// are what Claude Code's own document holds, and a harness handed two
	// sentinels and a date alone is reading a login that is missing everything
	// it decides with. A field the catalog does not name stays on the node,
	// whatever the object holds; Store.Siblings is where that is held to.
	//
	// Empty when nobody has logged this service in on the host yet, which is
	// the first login SBX-11.2 is about: there is no document to copy from, and
	// the harness in the guest writes the rest of the login itself. Empty too
	// for a grant whose catalog entry carries nothing.
	HostFields map[string]any
}

// GrantID names one topic's grant of one service, as the runtime addresses it
// on the node's broker socket.
//
// The separator is unambiguous because a **topic id** cannot contain `/`:
// `daemon/sandbox/vm`'s `topicID` regexp holds one to
// `^[A-Za-z0-9][A-Za-z0-9_-]*$`, so the first `/` is always the one this put
// there. Catalog names cannot contain `/` either, but that is not what carries
// the argument — the split reads left to right, so it is the left half that has
// to be free of separators.
func GrantID(topic, service string) string { return topic + "/" + service }

// SplitGrantID reads a grant id back. A caller that gets false was handed
// something the node never minted, and is expected to refuse it rather than
// look it up: the broker has one socket for every VM on the machine, and an id
// it cannot read into a topic and a service is not a grant it can answer for.
//
// Both halves are checked, not just the service. The topic half is what makes
// the separator unambiguous, so taking it on trust would be trusting exactly
// the thing that has to be true.
func SplitGrantID(id string) (topic, service string, ok bool) {
	topic, service, ok = strings.Cut(id, "/")
	if !ok || !topicHalf(topic) || !catalogName(service) {
		return "", "", false
	}
	return topic, service, true
}

// topicHalf is the shape a grant id's topic half may have. It restates
// `daemon/sandbox/vm`'s `topicID` regexp rather than sharing it, because that
// file is behind the sandbox build tags and this one is read by every build.
// The two agreeing is asserted by a test.
func topicHalf(topic string) bool {
	if topic == "" {
		return false
	}
	for i, r := range topic {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case (r == '-' || r == '_') && i > 0:
		default:
			return false
		}
	}
	return true
}

// DefaultCatalog is the catalog embedded in the binary.
func DefaultCatalog() (*Catalog, error) {
	var cat Catalog
	if err := decodeStrict(defaultServices, &cat); err != nil {
		return nil, fmt.Errorf("embedded service catalog: %w", err)
	}
	if err := cat.Validate(); err != nil {
		return nil, fmt.Errorf("embedded service catalog: %w", err)
	}
	return &cat, nil
}

// Validate reports the first rule the catalog breaks.
func (c *Catalog) Validate() error {
	for name, svc := range c.Services {
		if !catalogName(name) {
			return fmt.Errorf("services: %q is not a service name", name)
		}
		for i, host := range svc.Network.Allow {
			if err := checkHost(host); err != nil {
				return fmt.Errorf("services.%s.network.allow[%d]: %w", name, i, err)
			}
		}
		refused := strings.TrimSpace(svc.Refused)
		switch {
		case svc.Refused != "" && refused == "":
			// The reason is the entire entry, and a project's config check
			// prints it as the whole message. Blank, that message trails off
			// after the colon and says nothing at all.
			return fmt.Errorf("services.%s.refused: is blank; the reason is what a project is told", name)
		case refused != "" && (svc.Static != nil || svc.OAuth != nil):
			return fmt.Errorf("services.%s: is refused and also carries a credential; a refused service has neither static nor oauth", name)
		case refused != "" && len(svc.Network.Allow) > 0:
			// Egress for a service nothing may be granted for would open a
			// route to a provider the guest has no way to authenticate to, on
			// the strength of an entry that exists to say no.
			return fmt.Errorf("services.%s: is refused and also allows network; a refused service opens nothing", name)
		case refused != "":
		case svc.Static == nil && svc.OAuth == nil && len(svc.Network.Allow) > 0:
			// A network-only entry: ordinary egress with no credential, which
			// the topic's Claude Desktop switch opens.
		case svc.Static != nil && svc.OAuth != nil:
			return fmt.Errorf("services.%s: has both static and oauth; a service is one or the other", name)
		case svc.Static != nil:
			if err := svc.Static.validate(); err != nil {
				return fmt.Errorf("services.%s.static.%w", name, err)
			}
		case svc.OAuth != nil:
			// The entry's own network.allow travels with it: it is composed
			// into the topic's egress when a project selects this service, so
			// it is one of the things that can open a mint endpoint's route.
			if err := svc.OAuth.validate(Network{Allow: svc.Network.Allow}); err != nil {
				return fmt.Errorf("services.%s.oauth.%w", name, err)
			}
		default:
			return fmt.Errorf("services.%s: is neither static, oauth, refused nor network-only", name)
		}
	}
	return c.checkGuestVariables()
}

// checkGuestVariables holds the catalog to one guest environment variable per
// OAuth service. The name is derived from the service's, and the derivation is
// not injective — `-` and `_` are both legal in a catalog name and both become
// `_` — so `acme-models` beside `acme_models` is two grants the guest can only
// hold one of.
//
// Refused here as well as at the boot that would install them, so an invalid
// shipped catalog fails at startup. The names are sorted so the pair in the
// error does not depend on map order.
func (c *Catalog) checkGuestVariables() error {
	owners := make(map[string]string, len(c.Services))
	for _, name := range slices.Sorted(maps.Keys(c.Services)) {
		if c.Services[name].OAuth == nil {
			continue
		}
		// One role is enough: both variables carry the same suffix, so two
		// services collide on both or on neither.
		variable := OAuthEnvVar("ACCESS", name)
		if owner, taken := owners[variable]; taken {
			return fmt.Errorf(
				"services.%s: needs the same guest variable as services.%s (%s); rename one",
				name, owner, variable,
			)
		}
		owners[variable] = name
	}
	return nil
}

// OAuthEnvVar names the guest environment variable one grant's sentinel is
// injected into: internal, per role and per service. The service name is the
// catalog's, which is lower-case letters, digits, `-` and `_`, so upper-casing
// it and turning `-` into `_` under a fixed prefix always yields a valid
// environment variable name.
//
// Per service rather than one pair for the whole topic because the guest has
// one environment: two grants writing DISTRIBUTED_INTERNAL_OAUTH_ACCESS would
// leave a topic that selected two providers holding one sentinel, with no error
// anywhere to say which. The derivation is not injective, which is what
// checkGuestVariables is for.
func OAuthEnvVar(role, service string) string {
	return "DISTRIBUTED_INTERNAL_OAUTH_" + role + "_" +
		strings.ToUpper(strings.ReplaceAll(service, "-", "_"))
}

func (s *StaticService) validate() error {
	if !envName.MatchString(s.Env) {
		return fmt.Errorf("env: %q is not a valid environment variable name", s.Env)
	}
	return validateInject(s.Inject)
}

func (o *OAuthService) validate(network Network) error {
	if _, err := endpointHost(o.TokenEndpoint); err != nil {
		return fmt.Errorf("tokenEndpoint: %w", err)
	}
	switch o.Flow {
	case "", FlowCode, FlowDevice:
	default:
		return fmt.Errorf("flow: %q is not a flow; the flows are %q and %q", o.Flow, FlowCode, FlowDevice)
	}
	switch o.TokenShape {
	case "", TokenShapeOpaque, TokenShapeJWT:
	default:
		return fmt.Errorf("tokenShape: %q is not a shape; the shapes are %q and %q",
			o.TokenShape, TokenShapeOpaque, TokenShapeJWT)
	}
	// The pair is required exactly when the flow needs it, in both directions:
	// a device flow without the endpoints is a grant nothing can obtain, and
	// endpoints under a code flow are two URLs the runtime is never told about
	// and the firewall never opens — a catalog that reads as if it supports a
	// device login and does not.
	switch {
	case o.GrantFlow() == FlowDevice && o.Device == nil:
		return fmt.Errorf("device: is required when flow is %q", FlowDevice)
	case o.GrantFlow() != FlowDevice && o.Device != nil:
		return fmt.Errorf("device: is only for flow %q, and this entry is %q", FlowDevice, o.GrantFlow())
	case o.Device != nil:
		if err := o.Device.validate(o.TokenEndpoint, o.Fields); err != nil {
			return fmt.Errorf("device.%w", err)
		}
	}
	if err := validateInject(o.Inject); err != nil {
		return err
	}
	for i, in := range o.Inject {
		if in.Scheme != SchemeBearer {
			return fmt.Errorf("inject[%d].scheme: OAuth injection requires %q", i, SchemeBearer)
		}
	}
	if o.Fields.Access == "" || o.Fields.Refresh == "" {
		return fmt.Errorf("fields: access and refresh both name a response field, got %q and %q",
			o.Fields.Access, o.Fields.Refresh)
	}
	omitted := make(map[string]bool, len(o.OmitTokenResponseFields))
	for i, field := range o.OmitTokenResponseFields {
		// Caller validation: a field must be distinct from anything the grant
		// stores or substitutes, so the runtime can discard it altogether.
		if strings.TrimSpace(field) == "" || omitted[field] {
			return fmt.Errorf("omitTokenResponseFields[%d]: requires a distinct nonblank field name", i)
		}
		if field == o.Fields.Access || field == o.Fields.Refresh || (o.Device != nil && slices.Contains(o.Device.PollSecrets, field)) {
			return fmt.Errorf("omitTokenResponseFields[%d]: %q is already a substituted token field", i, field)
		}
		omitted[field] = true
	}
	for i, m := range o.Mint {
		if err := m.validate(o, network); err != nil {
			return fmt.Errorf("mint[%d].%w", i, err)
		}
	}
	if err := o.endpointsDoNotCollide(); err != nil {
		return err
	}
	if o.Source != nil {
		if err := o.Source.validate(); err != nil {
			return fmt.Errorf("source.%w", err)
		}
	} else if len(o.Seed) > 0 {
		return errors.New("source: is required when the runtime seeds an OAuth grant")
	}
	if o.OpenCode != nil {
		// Caller validation: native SQLite authority cannot also seed JSON files.
		if o.Source != nil || len(o.Seed) != 0 {
			return errors.New("opencode: cannot be combined with source or seed file mappings")
		}
		if strings.TrimSpace(o.OpenCode.Integration) == "" || strings.TrimSpace(o.OpenCode.Method) == "" {
			return errors.New("opencode: integration and method are required")
		}
		seen := map[string]bool{}
		for _, key := range o.OpenCode.Carry {
			if key == "" || key == "access" || key == "refresh" || seen[key] {
				return errors.New("opencode.carry: requires distinct non-token metadata names")
			}
			seen[key] = true
		}
	}
	for i, s := range o.Seed {
		if err := (GrantFile{Path: s.Path, Object: s.Object, Access: s.Access, Refresh: s.Refresh}).validate(); err != nil {
			return fmt.Errorf("seed[%d].%w", i, err)
		}
		if err := s.validateFields(); err != nil {
			return fmt.Errorf("seed[%d].%w", i, err)
		}
	}
	return nil
}

// validateFields holds a seed's constants apart from its mapped keys. A
// constant written over the access, refresh or expires key would put catalog
// text where the sentinel or the expiry belongs, and the merge — which writes
// the mapped keys last — would silently drop it.
func (s Seed) validateFields() error {
	mapped := map[string]string{s.Access: "access", s.Refresh: "refresh"}
	if s.Expires != "" {
		mapped[s.Expires] = "expires"
	}
	for key, value := range s.Fields {
		if strings.TrimSpace(key) == "" {
			return errors.New("fields: has an empty key")
		}
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("fields[%s]: is empty", key)
		}
		if role, clash := mapped[key]; clash {
			return fmt.Errorf("fields[%s]: conflicts with the %s token mapping; a constant field cannot use the same key", key, role)
		}
	}
	return nil
}

// mintDefaultPort is the port a mint endpoint that names none is reached on,
// and it is also what an inject domain or an endpoint URL without a port opens.
// The two have to be the same number or the reachability check below would pass
// a pair the firewall does not actually connect.
const mintDefaultPort = 443

// TCPPort is the port this endpoint is reached on, with the default applied.
func (m MintEndpoint) TCPPort() int {
	if m.Port == nil {
		return mintDefaultPort
	}
	return *m.Port
}

// validate holds a mint endpoint to at least the fork runtime's own rules, so a
// catalog the runtime would refuse at boot is refused here, where the file that
// is wrong can be named. It is stricter than the runtime in one place — the
// port — and mintReachable says why.
func (m MintEndpoint) validate(o *OAuthService, network Network) error {
	if m.Host == "" {
		return errors.New("host: is empty")
	}
	// The host is compared with the TLS SNI, which carries no scheme, port or
	// path, so anything but a bare hostname could never match.
	if strings.ContainsAny(m.Host, "/@:?# \t\r\n\x00") {
		return fmt.Errorf("host: %q is not a bare hostname", m.Host)
	}
	// And a hostname by the same rule as every other destination in this file,
	// which is what the schema already says. Two reasons beyond tidiness: a
	// leading-dot suffix is a destination, not a host the SNI can equal; and
	// the comparisons below fold case with Unicode's rules while the runtime
	// folds with ASCII's, so a host outside ASCII could match an inject domain
	// here and match nothing there — the catalog looser than the runtime, which
	// is the one direction mintReachable promises never to be.
	if strings.HasPrefix(m.Host, ".") {
		return fmt.Errorf("host: %q is a domain suffix; a mint endpoint names one exact host", m.Host)
	}
	if err := checkHost(m.Host); err != nil {
		return fmt.Errorf("host: %w", err)
	}
	if !strings.HasPrefix(m.Path, "/") {
		return fmt.Errorf("path: %q does not start with /", m.Path)
	}
	if strings.Contains(m.Path, "?") {
		return fmt.Errorf("path: %q carries a query string; the request's own query is dropped before the comparison, so this could never match", m.Path)
	}
	// Everything at or below U+0020, and U+007F: none of it could survive the
	// HTTP request line this path is matched against. Spelled as a range rather
	// than as a list of the usual suspects so the schema can carry the same rule
	// as a character class that RE2 and a browser's regex engine read alike —
	// `\s` does not mean the same thing to both.
	if i := strings.IndexFunc(m.Path, func(r rune) bool { return r <= 0x20 || r == 0x7f }); i >= 0 {
		return fmt.Errorf("path: %q contains a control character or a space at byte %d", m.Path, i)
	}
	// And a path the runtime could ever be looking at. It compares a request
	// target byte for byte, so it first refuses any target it would have to
	// normalise — a percent-encoding, a doubled slash, a `;` or `#`, a `.` or
	// `..` segment. A configured path carrying one of those is therefore a path
	// no request can ever be matched against: the entry reads as correct and the
	// endpoint is never recognised, which is the failure this whole validation
	// exists to prevent, arriving through the one field the host and port rules
	// do not cover.
	if i := strings.IndexAny(m.Path, "%;#"); i >= 0 {
		return fmt.Errorf("path: %q contains %q at byte %d; the runtime refuses a request target it would have to normalise, so this path could never be matched", m.Path, m.Path[i], i)
	}
	if strings.Contains(m.Path, "//") {
		return fmt.Errorf("path: %q has an empty segment; the runtime refuses a request target it would have to normalise, so this path could never be matched", m.Path)
	}
	for _, segment := range strings.Split(m.Path, "/") {
		if segment == "." || segment == ".." {
			return fmt.Errorf("path: %q has a %q segment; the runtime refuses a request target it would have to normalise, so this path could never be matched", m.Path, segment)
		}
	}
	if m.Field == "" {
		return errors.New("field: is empty; nothing names the secret in the response")
	}
	if m.Port != nil && (*m.Port < 1 || *m.Port > 65535) {
		return fmt.Errorf("port: %d is not a TCP port", *m.Port)
	}
	return o.mintReachable(m, network)
}

// endpointsDoNotCollide refuses a pair of this grant's endpoints that the
// runtime could never tell apart, which is the last shape of "reads as correct
// and never fires".
//
// Three readings decide it, and the first is that **a query belongs to the
// endpoint it was written on**. An endpoint carrying one is compared whole: only
// its own target reaches it. An endpoint carrying none is compared by path,
// against a target whose query has been stripped — so it is reached at every
// target a queried neighbour on the same path is.
//
// The second is *equivalence*: a path equal only once a trailing slash is
// trimmed or letter case is folded. An equivalent match fails the request
// outright rather than being resolved — which spelling the upstream host treats
// as one route is not something to guess when a credential rides on the answer
// — and there is no "unless something else matched exactly" exemption. So a pair
// where at least one side is unqueried and their paths are equivalent leaves
// **both** unreachable. Two queried endpoints escape it, because a queried
// endpoint never reports an equivalent match at all.
//
// The third is the **order the proxy resolves in**: a target matching the token
// or poll endpoint is handled as that and nothing later is asked, a device-code
// endpoint is asked next, and a mint endpoint last. Of two endpoints a request
// reaches, only the earlier ever fires — so sharing a target is a collision, and
// so is sharing a path when the unqueried side is the earlier one. The other way
// round both live: the queried side claims its own target and the bare path
// falls through.
//
// One pair is exempt from the first and the third of those, and not from the
// second. The token endpoint and the poll endpoint are not resolved by URL
// against each other — the sentinel in the request body is what tells a poll
// from a refresh — so they may be the same URL, which is what most device flows
// are, or the same path with a query between them. Equivalence still takes them
// down: it is checked before any of the resolving, against every endpoint on the
// connection alike, so a trailing slash between the two fails every request.
//
// This is per grant where the runtime's rule is per connection: it scans every
// grant the connection carries, and two *services* sharing an inject domain
// could collide the same way. A catalog cannot see which services a project
// will select together, so what is enforced here is that an entry does not
// break itself.
func (o *OAuthService) endpointsDoNotCollide() error {
	// rank is the order the proxy resolves a request in: a target matching a
	// token or poll endpoint is handled as that and nothing later is asked, a
	// device-code endpoint is asked next, and a mint endpoint last. So of two
	// endpoints a request reaches, only the lower rank ever fires.
	const (
		rankToken = iota
		rankDeviceCode
		rankMint
	)
	type endpoint struct {
		label, host, port, target, path string
		queried                         bool
		rank                            int
	}
	var endpoints []endpoint
	var failed error
	add := func(label, rawURL string, rank int) {
		// endpointHost has already parsed this same string with this same
		// function and returned before now if it failed, so this cannot fire.
		// It is reported rather than dropped because dropping it would narrow
		// the check silently, and this function's whole job is to notice what
		// nothing else would.
		parsed, err := url.Parse(rawURL)
		if err != nil {
			failed = fmt.Errorf("%s: %q is not a URL", label, rawURL)
			return
		}
		host, port := SplitHost(parsed.Host)
		if port == "" {
			port = strconv.Itoa(mintDefaultPort)
		}
		// The whole target, query included, because that is what the runtime
		// configures itself with. The path is kept beside it because the two
		// are compared under different rules — see below.
		target := parsed.RequestURI()
		endpoints = append(endpoints, endpoint{
			label: label, host: host, port: port, target: target,
			path: parsed.EscapedPath(), queried: strings.Contains(target, "?"), rank: rank,
		})
	}
	add("tokenEndpoint", o.TokenEndpoint, rankToken)
	if o.Device != nil {
		add("device.codeEndpoint", o.Device.CodeEndpoint, rankDeviceCode)
		add("device.pollEndpoint", o.Device.PollEndpoint, rankToken)
	}
	if failed != nil {
		return failed
	}
	for i, m := range o.Mint {
		endpoints = append(endpoints, endpoint{
			label: fmt.Sprintf("mint[%d]", i), host: m.Host,
			port: strconv.Itoa(m.TCPPort()), target: m.Path, path: m.Path, rank: rankMint,
		})
	}
	for i, one := range endpoints {
		for _, other := range endpoints[i+1:] {
			if !strings.EqualFold(one.host, other.host) || one.port != other.port {
				continue
			}
			// An endpoint that carries a query of its own is compared whole;
			// one that does not is compared by path, against a target whose
			// query has been stripped. The rule is the endpoint's rather than
			// the pair's, which is what makes a mixed pair the interesting one.
			equivalentPaths := one.path != other.path &&
				strings.EqualFold(
					strings.TrimSuffix(one.path, "/"), strings.TrimSuffix(other.path, "/"),
				)
			switch {
			case one.target == other.target:
				// One endpoint written twice is the token endpoint and the poll
				// endpoint, which is what most device flows are. Any other pair
				// is one endpoint the proxy reaches and one it never does.
				if one.rank == rankToken && other.rank == rankToken {
					continue
				}
				return fmt.Errorf(
					"%s: %q is the same target as %s's; the proxy resolves a request to one endpoint, so the second would never be reached",
					other.label, other.target, one.label,
				)
			case equivalentPaths && (!one.queried || !other.queried):
				// The unqueried one reports an equivalent match for every
				// target the other is reached at, and an equivalent match fails
				// the request outright rather than being resolved.
				return fmt.Errorf(
					"%s: %q is the same path as %s's %q once a trailing slash and letter case are set aside; the runtime refuses a request that matches two endpoints equivalently, so neither would ever be reached",
					other.label, other.target, one.label, one.target,
				)
			case one.queried != other.queried && one.path == other.path:
				// One carries a query and the other does not, on one path. The
				// unqueried one matches the queried one's target too, because
				// the target's query is stripped before the comparison — so if
				// it is also resolved first, the queried one never fires. The
				// other way round both are reachable: the queried one claims
				// its own target and the bare path falls through.
				plain, queried := one, other
				if one.queried {
					plain, queried = other, one
				}
				// The token and poll endpoints are the exception here as they
				// are above: the proxy does not tell them apart by URL, so a
				// query between them separates nothing and breaks nothing.
				if plain.rank == rankToken && queried.rank == rankToken {
					continue
				}
				if plain.rank > queried.rank {
					continue
				}
				return fmt.Errorf(
					"%s: %q is reached at every target %s's %q is, and is resolved first; the second would never be reached",
					plain.label, plain.target, queried.label, queried.target,
				)
			}
		}
	}
	return nil
}

// mintReachable reports whether this endpoint is one the entry may declare and
// whether a request to it would arrive at all, which takes two things rather
// than one.
//
// The grant has to **name** the host, which is the runtime's own rule: the host
// is the token endpoint's, or one of the inject domains, matched exactly and
// case-insensitively as `HostPattern::Exact` does. The connection loads the
// grant for the mint endpoint's own host and port, so this half is not what
// makes the endpoint reachable — it holds a grant to the hosts it declares,
// rather than letting one mint entry extend it to a host nothing else in the
// entry mentions.
//
// And the firewall has to **open** it. That is the half the runtime cannot
// check and this catalog can, because a selected service's egress is composed
// from exactly three things this entry holds: its `network.allow` lines, its
// inject domains and its endpoint URLs. `networkPolicy` turns each into one
// rule at one port, defaulting to 443 — so an inject domain written without a
// port opens 443 and nothing else, and a mint endpoint naming port 8443 on that
// host would be denied before the proxy ever saw the request. It would pass the
// runtime's own validation and silently do nothing, which is what this feature
// exists to prevent.
//
// A project's own `network.allow` can open a route too, and is deliberately not
// counted: it is not in this file, it differs per project, and a catalog entry
// that only works for projects that happen to name the right host is an entry
// whose failure nobody could explain. What is required is that the entry opens
// its own mint endpoints.
func (o *OAuthService) mintReachable(m MintEndpoint, network Network) error {
	named := false
	if tokenHost, err := endpointHost(o.TokenEndpoint); err == nil {
		named = strings.EqualFold(hostWithoutPort(tokenHost), m.Host)
	}
	for _, in := range o.Inject {
		named = named || strings.EqualFold(in.Domain, m.Host)
	}
	if !named {
		return fmt.Errorf("host: %q is neither an inject domain nor the token endpoint's host; nothing else in this grant names it, and one mint entry may not extend the grant there", m.Host)
	}

	declared := slices.Clone(network.Allow)
	for _, in := range o.Inject {
		declared = append(declared, in.Domain)
	}
	for _, endpoint := range o.Endpoints() {
		if authority, err := endpointHost(endpoint); err == nil {
			declared = append(declared, authority)
		}
	}
	for _, entry := range declared {
		if opensHostPort(entry, m.Host, m.TCPPort()) {
			return nil
		}
	}
	return fmt.Errorf(
		"port: nothing this service declares opens %s:%d, so the firewall denies the request before the proxy reads the response; give it an inject domain, an endpoint or a network.allow line naming that port",
		m.Host, m.TCPPort(),
	)
}

// opensHostPort reports whether one declared destination opens this exact host
// and port, reading the entry the way the firewall does.
//
// The port is compared as a number rather than as text. `checkHost` accepts a
// zero-padded port and the runtime parses it, so `08443` and `8443` are one
// port to the firewall — comparing the digits would make them two here and
// refuse a catalog that works, which is this function's own failure mode in
// miniature.
//
// A leading dot is a domain suffix covering the domain and everything under it,
// which is `Destination::DomainSuffix` in the runtime, matched at the apex or on
// a label boundary.
func opensHostPort(entry, host string, port int) bool {
	if declaredPort(entry) != port {
		return false
	}
	return coversHost(entry, host)
}

// coversHost is the host half of opensHostPort, without the port: whether one
// declared destination names this host, exactly or as the leading-dot suffix
// of a domain it sits under.
//
// The two sides are not symmetric, and only one of them may be a suffix. The
// entry is a declared destination, so a leading dot there means "this domain
// and everything under it". The host is a concrete destination being tested —
// an inject domain, or a mint endpoint's host — and a leading dot on that side
// matches nothing here. `checkHost` lets an operator write a suffix as an
// inject domain, and a login carrying one would be a login no project claim
// could ever contest: brokeredLogins would compose it beside a secret that does
// contest the host. No shipped entry does it, and refusing one is the catalog's
// call rather than this function's, so it is named here instead of silently
// working out differently than it reads.
//
// It is its own function because the two callers disagree about ports on
// purpose. The firewall opens a destination at the port it was written with,
// so opensHostPort checks both. A secret's substitution does not: the runtime
// is handed the host with the port stripped (`NewStaticSecrets`), so a project
// that writes `api.anthropic.com:8443` claims that host for every connection to
// it — and brokeredLogins has to read the claim the way the runtime will,
// or a claim with a port on it would be missed and the login composed into a
// host the project is already substituting toward.
func coversHost(entry, host string) bool {
	declaredHost, _ := SplitHost(entry)
	suffix, isSuffix := strings.CutPrefix(declaredHost, ".")
	if !isSuffix {
		return strings.EqualFold(declaredHost, host)
	}
	return strings.EqualFold(host, suffix) ||
		(len(host) > len(suffix)+1 && strings.EqualFold(host[len(host)-len(suffix)-1:], "."+suffix))
}

// declaredPort is the port one destination asks for, with the default the
// firewall applies to an entry naming none.
//
// The parse cannot fail here. SplitHost returns a port only when it is a run of
// digits, so the one error Atoi could give is ErrRange — and every destination
// Catalog.Validate reaches this from has already been through checkHost, which
// parsed the same text and held it to 1..65535. The error is discarded rather
// than branched on because a branch nothing can reach is a branch nothing can
// test; on a range error Atoi answers the clamped bound rather than zero, and
// neither that nor any other number outside 1..65535 can equal a port a mint
// endpoint may name, so such an entry would open nothing.
//
// The invariant belongs to Catalog.Validate rather than to this function's
// signature: a test that built an OAuthService by hand and called validate on it
// directly would be relying on the hostnames it chose being valid, not on
// checkHost having run.
func declaredPort(entry string) int {
	_, text := SplitHost(entry)
	if text == "" {
		return mintDefaultPort
	}
	number, _ := strconv.Atoi(text)
	return number
}

// hostWithoutPort drops the `:port` an endpoint URL's authority may carry.
func hostWithoutPort(authority string) string {
	host, _ := SplitHost(authority)
	return host
}

func (f GrantFile) validate() error {
	// Caller validation: the native adapter patches Claude's fixed OAuth shape,
	// never arbitrary fields or another provider's credential object.
	if f.Native != "" {
		if f.Native != "claude-code" {
			return fmt.Errorf("native: unknown kind %q", f.Native)
		}
		if f.Object != "claudeAiOauth" || f.Access != "accessToken" || f.Refresh != "refreshToken" || f.Expires != "expiresAt" || f.Scopes != "scopes" {
			return errors.New("native: claude-code requires its native object, token, expiry and scopes mappings")
		}
	}
	for _, field := range []struct{ name, value string }{
		{"path", f.Path}, {"object", f.Object}, {"access", f.Access}, {"refresh", f.Refresh},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%s: is empty", field.name)
		}
	}
	// A carried name that is one of the mapped keys is the seed overwriting its
	// own sentinel with the host's real token, or the expiry with a stale one.
	// The mapped keys are written after the carried fields in mergeOAuthSeed and
	// would win, so this never leaks — but a catalog that asked for it is wrong
	// about what it is asking for, and is refused where the file can be named.
	mapped := map[string]string{f.Access: "access", f.Refresh: "refresh"}
	if f.Expires != "" {
		mapped[f.Expires] = "expires"
	}
	// The scopes field is deliberately not one of those: it is the one mapped
	// key a `carry` list is meant to name, because the node writes it once
	// when it creates the document and the guest reads it from there like any
	// other fact of the login. It still may not collide with a token or the
	// expiry, which would be a sentinel or a date written where scopes belong.
	if f.Scopes != "" {
		if key, is := mapped[f.Scopes]; is {
			return fmt.Errorf("scopes: %q is the %s key", f.Scopes, key)
		}
	}
	named := make(map[string]struct{}, len(f.Carry))
	for i, field := range f.Carry {
		if strings.TrimSpace(field) == "" {
			return fmt.Errorf("carry[%d]: is empty", i)
		}
		if key, is := mapped[field]; is {
			return fmt.Errorf("carry[%d]: %q is the %s key and is never carried", i, field, key)
		}
		if _, repeated := named[field]; repeated {
			return fmt.Errorf("carry[%d]: %q is named twice", i, field)
		}
		named[field] = struct{}{}
	}
	return nil
}

// validate mirrors the fork runtime's own rules for the endpoint trio, so a
// catalog that would be refused at boot is refused here, where the file that
// is wrong can be named.
func (d *DeviceFlow) validate(tokenEndpoint string, fields Fields) error {
	if _, err := endpointHost(d.CodeEndpoint); err != nil {
		return fmt.Errorf("codeEndpoint: %w", err)
	}
	if _, err := endpointHost(d.PollEndpoint); err != nil {
		return fmt.Errorf("pollEndpoint: %w", err)
	}
	// The poll endpoint may be the token endpoint — most providers serve both
	// from one URL — but the device code endpoint may not be either of them.
	// It is the one request in the flow that carries no secret and is
	// forwarded untouched, and a URL that is also a token endpoint would be
	// forwarded untouched too.
	if d.CodeEndpoint == tokenEndpoint {
		return fmt.Errorf("codeEndpoint: is also the token endpoint; the request the proxy forwards untouched cannot be the one it reads tokens out of")
	}
	if d.CodeEndpoint == d.PollEndpoint {
		return fmt.Errorf("codeEndpoint: is also the poll endpoint; the request the proxy forwards untouched cannot be the one it reads tokens out of")
	}
	seen := map[string]struct{}{}
	for i, field := range d.PollSecrets {
		if strings.TrimSpace(field) == "" {
			return fmt.Errorf("pollSecrets[%d]: is empty", i)
		}
		if _, dup := seen[field]; dup {
			return fmt.Errorf("pollSecrets[%d]: %q is named twice", i, field)
		}
		seen[field] = struct{}{}
		// A token field named here would be sentinel-replaced twice, once as
		// the grant it is and once as a connection-local extra, and the second
		// substitution is the one the guest would keep.
		if field == fields.Access || field == fields.Refresh {
			return fmt.Errorf("pollSecrets[%d]: %q is already a token field; name only the extras beside them", i, field)
		}
	}
	return nil
}

// endpointHost holds every catalogued endpoint to one shape: an https URL with
// a hostname the firewall can open, never an IP literal.
func endpointHost(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("%q is not an https URL", endpoint)
	}
	// Userinfo is dropped by url.Parse into its own field, so a URL carrying it
	// would yield a host here that the runtime — which takes everything between
	// `https://` and the first `/` — does not agree with. Two readings of one
	// endpoint is how a mint endpoint comes to name a host the runtime never
	// matches.
	if u.User != nil {
		return "", fmt.Errorf("%q carries userinfo; an endpoint is a host and a path", endpoint)
	}
	if err := checkHost(u.Host); err != nil {
		return "", err
	}
	return u.Host, nil
}

func validateInject(inject []Inject) error {
	if len(inject) == 0 {
		return fmt.Errorf("inject: no domains, so the value could travel nowhere")
	}
	for i, in := range inject {
		if err := checkHost(in.Domain); err != nil {
			return fmt.Errorf("inject[%d].domain: %w", i, err)
		}
		if in.Scheme != "" && in.Scheme != SchemeBearer {
			return fmt.Errorf("inject[%d].scheme: %q is not a scheme; the only one is %q",
				i, in.Scheme, SchemeBearer)
		}
	}
	return nil
}

// catalogName holds service names to what a project may reference them by.
func catalogName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}
