// Package vault defines project-declared GCP integrations and their local IAM setup.
// These declarations are not grants: the operator approves identities and applies IAM.
package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Config is the integrations section of .distributed/sandbox.yaml.
type Config struct {
	Profiles   map[string]Profile `yaml:"profiles" json:"profiles"`
	Registries []Registry         `yaml:"registries" json:"registries"`
	Secrets    []Secret           `yaml:"secrets" json:"secrets"`
}

// Profile is a named identity whose snapshot the operator may grant to a topic.
type Profile struct {
	GCP       GCPIdentity `yaml:"gcp" json:"gcp"`
	Network   Network     `yaml:"network" json:"network"`
	Terraform Terraform   `yaml:"terraform" json:"terraform"`
}

// Network holds destinations approved with a profile, not automatically at parse time.
type Network struct {
	Allow []string `yaml:"allow" json:"allow"`
}

// Terraform names an operator-local file, relative to the repository root or absolute.
type Terraform struct {
	Output string `yaml:"output" json:"output"`
}

// Registry maps one exact registry host to a separately approved build identity.
// Guest additionally authorizes the guest's own Docker pulls from that host,
// through docker-credential-distributed; without it the mapping serves the
// node's image build alone. It is part of the approval's identity, so flipping
// it retires the grant and asks the operator again.
type Registry struct {
	Host      string      `yaml:"host" json:"host"`
	GCP       GCPIdentity `yaml:"gcp" json:"gcp"`
	Guest     bool        `yaml:"guest" json:"guest"`
	Terraform Terraform   `yaml:"terraform" json:"terraform"`
}

// Secret names a `secrets.allow` entry whose value is minted by impersonating an
// identity rather than read out of `secrets.sources`. The hosts the value may
// travel to stay in `secrets.allow` under the same name, where every other
// project secret's do; this adds only who mints it. Name must be one of that
// map's keys, which sandbox.Config.Validate checks — vault config alone cannot
// see the rest of the document.
type Secret struct {
	Name      string      `yaml:"name" json:"name"`
	GCP       GCPIdentity `yaml:"gcp" json:"gcp"`
	Terraform Terraform   `yaml:"terraform" json:"terraform"`
	// Hosts is the `secrets.allow` entry under Name, copied in when the project
	// config is read. Not a document key — writing it here would be a second
	// place to say where the value may travel — and read for one thing: an
	// approval pins the destinations it was granted for, so whoever offers this
	// declaration for approval has to be able to see them.
	Hosts []string `yaml:"-" json:"hosts"`
}

// GCPIdentity references an existing service account unless Create requests ownership.
// DefaultProject is a tool default, never an implicit target for IAM bindings.
type GCPIdentity struct {
	ServiceAccount string       `yaml:"serviceAccount" json:"serviceAccount"`
	DefaultProject string       `yaml:"defaultProject" json:"defaultProject"`
	Create         bool         `yaml:"create" json:"create"`
	Bindings       []IAMBinding `yaml:"bindings" json:"bindings"`
}

// IAMBinding grants Role to the identity at exactly one scope: Project alone,
// Project/Location/Repository together, or Bucket alone. It is additive IAM.
type IAMBinding struct {
	Role       string `yaml:"role" json:"role"`
	Project    string `yaml:"project,omitempty" json:"project,omitempty"`
	Location   string `yaml:"location,omitempty" json:"location,omitempty"`
	Repository string `yaml:"repository,omitempty" json:"repository,omitempty"`
	Bucket     string `yaml:"bucket,omitempty" json:"bucket,omitempty"`
}

// UnmarshalYAML preserves the distinction between an absent scope key and an
// explicitly empty/null one. The latter must not widen repository IAM to a project.
func (b *IAMBinding) UnmarshalYAML(node *yaml.Node) error {
	var nodes map[string]yaml.Node
	if err := node.Decode(&nodes); err != nil {
		return fmt.Errorf("IAM binding: %w", err)
	}
	fields := make(map[string]string, len(nodes))
	for _, key := range slices.Sorted(maps.Keys(nodes)) {
		value := nodes[key]
		for value.Kind == yaml.AliasNode {
			value = *value.Alias
		}
		// Project config may use YAML aliases/merges, but every supplied
		// scope still has to be a string; null is not an omitted key.
		if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" {
			return fmt.Errorf("IAM binding.%s: must be a nonempty string when supplied", key)
		}
		fields[key] = value.Value
	}
	decoded, err := bindingFromFields(fields)
	if err != nil {
		return err
	}
	*b = decoded
	return nil
}

// UnmarshalJSON enforces the same presence rules as project YAML. Optional scope
// keys are omitted when marshaled, so valid bindings round-trip without empty keys.
func (b *IAMBinding) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("IAM binding: %w", err)
	}
	fields := make(map[string]string, len(raw))
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		var value string
		if err := json.Unmarshal(raw[key], &value); err != nil {
			return fmt.Errorf("IAM binding.%s: expected a string: %w", key, err)
		}
		fields[key] = value
	}
	decoded, err := bindingFromFields(fields)
	if err != nil {
		return err
	}
	*b = decoded
	return nil
}

func bindingFromFields(fields map[string]string) (IAMBinding, error) {
	var b IAMBinding
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		var target *string
		switch key {
		case "role":
			target = &b.Role
		case "project":
			target = &b.Project
		case "location":
			target = &b.Location
		case "repository":
			target = &b.Repository
		case "bucket":
			target = &b.Bucket
		default:
			// A custom decoder must retain sandbox.yaml's unknown-key refusal.
			return IAMBinding{}, fmt.Errorf("IAM binding: unknown field %s", key)
		}
		// The caller's explicitly supplied scope must not decode to absence.
		if strings.TrimSpace(fields[key]) == "" {
			return IAMBinding{}, fmt.Errorf("IAM binding.%s: must be a nonempty string when supplied", key)
		}
		*target = fields[key]
	}
	return b, nil
}

// Validate reports the first invalid key in deterministic profile-name order.
func (c Config) Validate() error {
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		key := fmt.Sprintf("profiles[%s]", name)
		// The caller uses the map key as a stable profile ID and CLI argument.
		if !matches(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`, name) {
			return fmt.Errorf("%s: name must start with a letter or digit and contain only letters, digits, _, . or -", key)
		}
		p := c.Profiles[name]
		if err := validateIdentity(p.GCP, p.Terraform, key); err != nil {
			return err
		}
		for i, host := range p.Network.Allow {
			if err := ValidateDestination(host); err != nil {
				return fmt.Errorf("%s.network.allow[%d]: %w", key, i, err)
			}
		}
	}
	type registryMapping struct {
		account string
		guest   bool
	}
	seen := make(map[string]registryMapping)
	for i, r := range c.Registries {
		key := fmt.Sprintf("registries[%d]", i)
		if err := ValidateDestination(r.Host); err != nil {
			return fmt.Errorf("%s.host: %w", key, err)
		}
		// The caller matches a registry authority exactly, never a domain suffix.
		if strings.HasPrefix(r.Host, ".") || r.Host != strings.ToLower(r.Host) {
			return fmt.Errorf("%s.host: use an exact lowercase hostname, optionally with a port", key)
		}
		if err := validateIdentity(r.GCP, r.Terraform, key); err != nil {
			return err
		}
		// Docker Hub's several names are one authority here, as they are
		// everywhere else a mapping is looked up.
		authority, err := ExactGrantHost(r.Host)
		if err != nil {
			return fmt.Errorf("%s.host: %w", key, err)
		}
		// The caller must never choose between two identities for the same host.
		if previous, ok := seen[authority]; ok && previous.account != r.GCP.ServiceAccount {
			return fmt.Errorf("%s.host: %q maps to conflicting service accounts", key, r.Host)
		} else if ok && previous.guest != r.Guest {
			// One host cannot both reach the guest and not reach it: the approval
			// row would say one thing and half the mapping mean the other.
			return fmt.Errorf("%s.guest: %q is declared both with and without guest access", key, r.Host)
		}
		seen[authority] = registryMapping{account: r.GCP.ServiceAccount, guest: r.Guest}
	}
	names := make(map[string]struct{}, len(c.Secrets))
	for i, s := range c.Secrets {
		key := fmt.Sprintf("secrets[%d]", i)
		// The name is the environment variable the minted value is substituted
		// for, and the `secrets.allow` key that says where it may travel.
		if !matches(`^[A-Za-z_][A-Za-z0-9_]*$`, s.Name) {
			return fmt.Errorf("%s.name: %q is not an environment variable name", key, s.Name)
		}
		// One name, one source: two declarations would be two identities minting
		// for one variable, and nothing downstream could choose between them.
		if _, again := names[s.Name]; again {
			return fmt.Errorf("%s.name: %q is declared twice", key, s.Name)
		}
		names[s.Name] = struct{}{}
		if err := validateIdentity(s.GCP, s.Terraform, key); err != nil {
			return err
		}
	}
	return nil
}

func validateIdentity(g GCPIdentity, tf Terraform, key string) error {
	// The caller impersonates an email, not a resource path or a human account.
	if !validServiceAccount(g.ServiceAccount) {
		return fmt.Errorf("%s.gcp.serviceAccount: %q is not a GCP service-account email", key, g.ServiceAccount)
	}
	if g.DefaultProject != "" && !validProject(g.DefaultProject) {
		return fmt.Errorf("%s.gcp.defaultProject: %q is not a project ID or number", key, g.DefaultProject)
	}
	// The generator can create user-managed accounts only, not Google's agents/defaults.
	if g.Create && (!matches(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`, g.ServiceAccount) || matches(`@(gcp-sa-|container-engine-robot\.|serverless-robot-prod\.)`, g.ServiceAccount)) {
		return fmt.Errorf("%s.gcp.create: requires a user-managed ACCOUNT@PROJECT.iam.gserviceaccount.com identity", key)
	}
	// The caller must name where requested setup is written; no inferred destination.
	if tf.Output == "" && (g.Create || len(g.Bindings) > 0) {
		return fmt.Errorf("%s.terraform.output: required when create or bindings request Terraform setup", key)
	}
	if tf.Output != "" && (strings.TrimSpace(tf.Output) != tf.Output || strings.ContainsAny(tf.Output, "\x00\r\n")) {
		return fmt.Errorf("%s.terraform.output: path contains surrounding whitespace, NUL or a newline", key)
	}
	// The caller receives native HCL for Terraform's automatic .tf loading.
	if tf.Output != "" && !strings.HasSuffix(tf.Output, ".tf") {
		return fmt.Errorf("%s.terraform.output: native HCL output must have a .tf extension", key)
	}
	for i, b := range g.Bindings {
		if err := b.validate(); err != nil {
			return fmt.Errorf("%s.gcp.bindings[%d].%w", key, i, err)
		}
	}
	return nil
}

func (b IAMBinding) validate() error {
	// The caller supplies literal IAM role names, not Terraform expressions.
	if !matches(`^(roles/[a-zA-Z0-9_.]+|projects/[a-z0-9-]+/roles/[a-zA-Z0-9_.]+|organizations/[0-9]+/roles/[a-zA-Z0-9_.]+)$`, b.Role) {
		return errors.New("role: expected roles/NAME, projects/PROJECT/roles/NAME or organizations/NUMBER/roles/NAME")
	}
	if b.Bucket != "" {
		// A declaration cannot silently choose one of two resource scopes.
		if b.Project != "" || b.Location != "" || b.Repository != "" {
			return errors.New("bucket: cannot be combined with project, location or repository")
		}
		if len(b.Bucket) < 3 || len(b.Bucket) > 222 || !matches(`^[a-z0-9][a-z0-9._-]*[a-z0-9]$`, b.Bucket) {
			return errors.New("bucket: expected a GCS bucket name, without gs:// or a path")
		}
		return nil
	}
	if !validProject(b.Project) {
		return errors.New("project: expected a project ID or number (or specify bucket instead)")
	}
	if b.Location == "" && b.Repository == "" {
		return nil
	}
	if !matches(`^[a-z][a-z0-9-]*$`, b.Location) {
		return errors.New("location: required with repository; expected a location name")
	}
	if !matches(`^([a-z][a-z0-9-]*|gcr\.io|us\.gcr\.io|eu\.gcr\.io|asia\.gcr\.io)$`, b.Repository) {
		return errors.New("repository: required with location; expected an Artifact Registry repository ID")
	}
	return nil
}

func validProject(project string) bool {
	return matches(`^([a-z][a-z0-9-]{4,28}[a-z0-9]|[1-9][0-9]*)$`, project)
}

func validServiceAccount(email string) bool {
	return matches(`^([a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{0,61}[a-z0-9]\.iam|[1-9][0-9]*-compute@developer|[a-z][a-z0-9-]*[a-z0-9]@appspot|[1-9][0-9]*@(cloudservices|cloudbuild))\.gserviceaccount\.com$`, email)
}

func matches(pattern, value string) bool {
	return regexp.MustCompile(pattern).MatchString(value)
}

// ValidateDestination is the shared sandbox/vault egress rule: an exact domain
// or leading-dot suffix, optionally with a port. IP literals and bare labels
// are refused because the runtime interprets bare labels as destination groups.
func ValidateDestination(entry string) error {
	// The caller passes these strings directly to the sandbox firewall.
	if strings.TrimSpace(entry) == "" {
		return errors.New("host is empty")
	}
	host, portText := SplitDestination(entry)
	if portText != "" {
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("%s: port must be a number between 1 and 65535", entry)
		}
	}
	suffix := strings.HasPrefix(host, ".")
	host = strings.TrimPrefix(host, ".")
	if host == "" {
		return fmt.Errorf("%s: no hostname", entry)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return fmt.Errorf("%s is an IP address; only hostnames are allowed", entry)
	}
	labels := strings.Split(host, ".")
	if suffix && len(labels) < 2 {
		return fmt.Errorf("%s: a leading-dot suffix needs a domain, not a single label", entry)
	}
	// The runtime reads a bare label as a group before considering a hostname:
	// accepting public or host would grant the internet or host machine instead.
	if len(labels) < 2 {
		return fmt.Errorf("%s: hostname must include a domain; bare labels are interpreted as destination groups (host, public, private, loopback, link-local, metadata, multicast)", entry)
	}
	for _, label := range labels {
		if !validDestinationLabel(label) {
			return fmt.Errorf("%s is not a hostname", entry)
		}
	}
	return nil
}

// Destination classification validates many unique hostnames. The label grammar
// is ASCII alphanumeric with interior hyphens; it needs no regexp compilation.
func validDestinationLabel(label string) bool {
	if label == "" || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, c := range []byte(label) {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// SplitDestination separates a destination's host and optional numeric port.
// Non-numeric suffixes remain part of the host, so validation rejects them.
func SplitDestination(entry string) (host, port string) {
	if strings.HasPrefix(entry, "[") {
		close := strings.IndexByte(entry, ']')
		if close > 1 {
			if close == len(entry)-1 {
				return entry[1:close], ""
			}
			if entry[close+1] == ':' && isDigits(entry[close+2:]) {
				return entry[1:close], entry[close+2:]
			}
		}
		return entry, ""
	}
	if _, err := netip.ParseAddr(entry); err == nil {
		return entry, ""
	}
	if i := strings.LastIndex(entry, ":"); i >= 0 && isDigits(entry[i+1:]) {
		return entry[:i], entry[i+1:]
	}
	return entry, ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
