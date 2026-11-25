package vault

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	AgentGrant  = "agent"
	BuildGrant  = "build"
	SecretGrant = "secret"
)

// ErrSecretWithdrawn is the hub saying an injection's approval is no longer
// current — withdrawn, retired, replaced, the GCP auth integration turned off,
// or never this caller's. It is the one refusal the node acts on rather than
// waits out: the value stops being served.
// Every other refusal is transient and leaves the current value in place, so
// the two are told apart by this error and never by reading a message.
var ErrSecretWithdrawn = errors.New("the injection is no longer approved for this topic")

// ErrRegistryWithdrawn is the hub saying the registry mapping behind a guest
// Docker pull is not approved to reach the guest — never was, withdrawn, or
// retired. It is told apart from a transient refusal by the hub's status and
// never by reading a message, so the guest's credential helper can answer "no
// credentials for this host" rather than report the node as broken.
var ErrRegistryWithdrawn = errors.New("the registry mapping is not approved for this topic's guest")

// ProfileSelection is an operator-approved snapshot, not a name to resolve from
// current project config. Approval is presence: a profile that is selected is
// on, and withdrawing one removes it from the selection.
type ProfileSelection struct {
	Name    string  `json:"name"`
	Profile Profile `json:"profile"`
}

// SecretSelection is an operator-approved minting snapshot for one named value —
// an injection, in what an operator reads. Name is the environment variable the
// value is substituted for. Hosts are the project's declared destinations for
// that name at approval time, carried so the approval row says where the minted
// value may go; they are not a vault egress contribution, because the project's
// own secret declaration already puts them in the sandbox network policy.
// Approval is presence, per name: the selection carries exactly the injections
// the operator chose.
type SecretSelection struct {
	Name  string      `json:"name"`
	GCP   GCPIdentity `json:"gcp"`
	Hosts []string    `json:"hosts"`
}

// Selection replaces the entire topic approval. A caller changing only Enabled
// must carry forward the pinned profiles, registries and secrets, not reread
// project config. Registries are separately approved build mappings; Enabled is
// the GCP auth master switch and gates both the agent profiles and the minted
// secrets (injections) under it. Registries are outside it: an image build runs
// without an agent.
type Selection struct {
	Enabled    bool               `json:"enabled"`
	Profiles   []ProfileSelection `json:"profiles"`
	Registries []Registry         `json:"registries"`
	Secrets    []SecretSelection  `json:"secrets"`
}

// Grant contains only approved runtime facts. Create, bindings and Terraform
// output are provisioning declarations and are never persisted in a grant.
// Name is set for agent and secret grants, Host for build grants. A current
// grant is approved: there is no per-grant switch, so withdrawing one retires
// it. Guest is meaningful for build grants only: it says the approval reaches
// the guest, not just the node. Retired means replaced or removed, retained only
// as evidence of tokens that may still be valid.
type Grant struct {
	ID          string      `json:"id"`
	Kind        string      `json:"kind"`
	Name        string      `json:"name,omitempty"`
	Host        string      `json:"host,omitempty"`
	GCP         GCPIdentity `json:"gcp"`
	Network     Network     `json:"network"`
	Guest       bool        `json:"guest,omitempty"`
	Retired     bool        `json:"retired"`
	IssuedUntil string      `json:"issuedUntil,omitempty"`
}

// SameIdentity compares approved runtime facts, not issuance or retirement.
// New grants are normalized by ApprovedGrants before comparison. The same
// comparison controls whether the store retains the existing grant ID.
func (g Grant) SameIdentity(other Grant) bool {
	// Withdrawing guest access retires a grant the guest could already use.
	return g.Kind == other.Kind && g.Name == other.Name && g.Host == other.Host &&
		g.Guest == other.Guest && sameRuntimeIdentity(g.GCP, other.GCP) &&
		slices.Equal(g.Network.Allow, other.Network.Allow)
}

// Status includes current selections and unexpired retired issuance evidence.
// Revision fences operator edits only: expiry recording and topic lifecycle do
// not advance it. Archived suspends issuance without changing the selections.
// AccessEpoch fences agent bearers across archive/unarchive, including when a
// node was offline throughout. It advances only on an actual archive transition.
type Status struct {
	Revision    int64  `json:"revision"`
	AccessEpoch uint64 `json:"accessEpoch"`
	Enabled     bool   `json:"enabled"`
	Archived    bool   `json:"archived"`
	// NetworkPending compares the enabled agent host union with the last
	// reported vault-only contribution. Archive changes issuance, not this policy.
	NetworkPending bool    `json:"networkPending"`
	Grants         []Grant `json:"grants"`
}

// ApprovedGrants validates caller-supplied runtime snapshots without requiring
// Terraform output. It returns a deterministic, independently owned list with
// no IDs; the store assigns IDs when an approval first becomes current.
func (s Selection) ApprovedGrants() ([]Grant, error) {
	grants := make([]Grant, 0, len(s.Profiles)+len(s.Registries)+len(s.Secrets))
	profiles := make(map[string]Profile, len(s.Profiles))
	for _, selected := range s.Profiles {
		// The caller must not provide two decisions for one profile name.
		if _, exists := profiles[selected.Name]; exists {
			return nil, fmt.Errorf("duplicate profile name %q", selected.Name)
		}
		hosts, err := NormalizeNetworkHosts(selected.Profile.Network.Allow)
		if err != nil {
			return nil, fmt.Errorf("profile %q network: %w", selected.Name, err)
		}
		p := Profile{GCP: runtimeIdentity(selected.Profile.GCP), Network: Network{Allow: hosts}}
		profiles[selected.Name] = p
		grants = append(grants, Grant{
			Kind: AgentGrant, Name: selected.Name, GCP: p.GCP, Network: p.Network,
		})
	}
	registries := make([]Registry, 0, len(s.Registries))
	hosts := make(map[string]Registry, len(s.Registries))
	for _, registry := range s.Registries {
		host, err := ExactGrantHost(registry.Host)
		if err != nil {
			return nil, fmt.Errorf("registry host: %w", err)
		}
		r := Registry{Host: host, GCP: runtimeIdentity(registry.GCP), Guest: registry.Guest}
		if previous, exists := hosts[r.Host]; exists {
			// Conflicting runtime defaults are ambiguous even for the same account.
			if !sameRuntimeIdentity(previous.GCP, r.GCP) {
				return nil, fmt.Errorf("registry host %q has conflicting identities", r.Host)
			}
			// How far the approval reaches is part of what is approved, so two
			// mappings that disagree about it are not one approval to collapse.
			if previous.Guest != r.Guest {
				return nil, fmt.Errorf("registry host %q has conflicting guest access", r.Host)
			}
			continue // Identical caller mappings approve the same exact host once.
		}
		hosts[r.Host] = r
		registries = append(registries, r)
		grants = append(grants, Grant{
			Kind: BuildGrant, Host: r.Host, GCP: r.GCP, Network: Network{Allow: []string{}},
			Guest: r.Guest,
		})
	}
	names := make(map[string]struct{}, len(s.Secrets))
	for _, secret := range s.Secrets {
		// The name is exported into the harness environment, and one name can
		// only stand for one value.
		if !matches(`^[A-Za-z_][A-Za-z0-9_]*$`, secret.Name) {
			return nil, fmt.Errorf("secret %q: name must be an environment variable name", secret.Name)
		}
		if _, exists := names[secret.Name]; exists {
			return nil, fmt.Errorf("duplicate secret name %q", secret.Name)
		}
		names[secret.Name] = struct{}{}
		identity := runtimeIdentity(secret.GCP)
		// Minting is impersonation: without an account there is nothing to mint from.
		if err := validateIdentity(identity, Terraform{}, fmt.Sprintf("secrets[%s]", secret.Name)); err != nil {
			return nil, err
		}
		hosts, err := NormalizeNetworkHosts(secret.Hosts)
		if err != nil {
			return nil, fmt.Errorf("secret %q hosts: %w", secret.Name, err)
		}
		grants = append(grants, Grant{
			Kind: SecretGrant, Name: secret.Name, GCP: identity, Network: Network{Allow: hosts},
		})
	}
	// Reuse config's name, identity and exact-registry validation on runtime-only
	// values. Provisioning declarations cannot impose generator requirements here.
	if err := (Config{Profiles: profiles, Registries: registries}).Validate(); err != nil {
		return nil, fmt.Errorf("approve vault grants: %w", err)
	}
	slices.SortFunc(grants, func(a, b Grant) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.Name+a.Host, b.Name+b.Host)
	})
	return grants, nil
}

func runtimeIdentity(g GCPIdentity) GCPIdentity {
	return GCPIdentity{ServiceAccount: g.ServiceAccount, DefaultProject: g.DefaultProject}
}

func sameRuntimeIdentity(a, b GCPIdentity) bool {
	return a.ServiceAccount == b.ServiceAccount && a.DefaultProject == b.DefaultProject
}

// CheckDeclaredGrants checks runtime snapshots from ApprovedGrants against the
// composed integrations. The caller supplies only grants that need approval.
func CheckDeclaredGrants(grants []Grant, declared Config) error {
	for _, grant := range grants {
		switch grant.Kind {
		case AgentGrant:
			profile, ok := declared.Profiles[grant.Name]
			if !ok {
				return fmt.Errorf("vault profile %q is not declared in the sandbox configuration", grant.Name)
			}
			if err := checkDeclaredIdentity("profile", grant, profile.GCP, profile.Network.Allow); err != nil {
				return err
			}
		case BuildGrant:
			matches := slices.ContainsFunc(declared.Registries, func(registry Registry) bool {
				host, err := ExactGrantHost(registry.Host)
				return err == nil && host == grant.Host && registry.Guest == grant.Guest &&
					sameRuntimeIdentity(registry.GCP, grant.GCP)
			})
			if !matches {
				return fmt.Errorf("vault registry %q has no matching host, GCP identity and guest access in the sandbox configuration", grant.Host)
			}
		case SecretGrant:
			i := slices.IndexFunc(declared.Secrets, func(secret Secret) bool { return secret.Name == grant.Name })
			if i < 0 {
				return fmt.Errorf("vault secret %q is not declared in the sandbox configuration", grant.Name)
			}
			secret := declared.Secrets[i]
			if err := checkDeclaredIdentity("secret", grant, secret.GCP, secret.Hosts); err != nil {
				return err
			}
		default:
			// A grant kind without a declaration rule cannot be approved.
			return fmt.Errorf("unknown vault grant kind %q", grant.Kind)
		}
	}
	return nil
}

func checkDeclaredIdentity(kind string, grant Grant, identity GCPIdentity, declaredHosts []string) error {
	if !sameRuntimeIdentity(grant.GCP, identity) {
		return fmt.Errorf("vault %s %q does not match the declared GCP identity", kind, grant.Name)
	}
	hosts, err := NormalizeNetworkHosts(declaredHosts)
	if err != nil {
		return fmt.Errorf("vault %s %q has invalid declared hosts: %w", kind, grant.Name, err)
	}
	if !slices.Equal(grant.Network.Allow, hosts) {
		return fmt.Errorf("vault %s %q does not match the declared hosts", kind, grant.Name)
	}
	return nil
}

// NormalizeNetworkHosts validates and canonicalizes a vault-only egress
// contribution. Exact hosts and suffix rules use the existing network validator;
// project/catalog/base rules must not be passed as part of this contribution.
func NormalizeNetworkHosts(hosts []string) ([]string, error) {
	normalized := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if err := ValidateDestination(host); err != nil {
			return nil, fmt.Errorf("vault network host: %w", err)
		}
		normalized = append(normalized, normalizeGrantHost(host))
	}
	slices.Sort(normalized)
	return slices.Compact(normalized), nil
}

// normalizeGrantHost is used only after ValidateDestination accepts the input.
func normalizeGrantHost(value string) string {
	host, port := SplitDestination(strings.ToLower(value))
	if port == "" {
		return host
	}
	// Validation established a numeric port in range; strip leading zeroes without
	// an integer parse that would duplicate that validation.
	port = strings.TrimLeft(port, "0")
	return host + ":" + port
}

// ExactGrantHost validates and canonicalizes a credential lookup authority.
// Suffix rules are valid profile egress but never registry credential mappings.
func ExactGrantHost(host string) (string, error) {
	if err := ValidateDestination(host); err != nil {
		return "", fmt.Errorf("vault registry host: %w", err)
	}
	// The caller requests a single authority, never every host under a suffix.
	if strings.HasPrefix(host, ".") {
		return "", fmt.Errorf("vault registry host %q must be exact", host)
	}
	return CanonicalRegistryHost(normalizeGrantHost(host)), nil
}
