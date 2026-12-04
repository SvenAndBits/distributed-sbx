package node

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

const VaultTokenEnv = "DISTRIBUTED_VAULT_TOKEN"

// 256 bits of entropy for a credential accepted on the non-loopback listener.
const vaultCredentialBytes = 32

var (
	ErrVaultUnauthorized = errors.New("a current sandbox vault bearer is required")
	ErrVaultDenied       = errors.New("this cloud profile is not enabled for this topic")
	ErrVaultUnavailable  = errors.New("cloud access is unavailable; check the topic integration in the hub")
	ErrTerraformUnwired  = errors.New("Terraform generation requires an enrolled node") //nolint:staticcheck // shown to the operator verbatim, like hubd's refusals
)

// VaultProfilesSource reads approved metadata only. Config declarations are never
// authority. VaultTokenSource asks hubd to resolve an immutable grant ID against
// the caller's bound access epoch, never the epoch a later status read discovers.
// SecretTokenSource mints the value behind one approved minted secret; its
// refusals are read through vault.ErrSecretWithdrawn and never by their words.
// RegistryTokenSource mints the credential behind one guest Docker pull from an
// approved registry mapping, named by its exact authority rather than by an ID:
// the guest knows only the host Docker asked it about. Its refusals are read
// through vault.ErrRegistryWithdrawn, the same way.
type (
	VaultProfilesSource       func(context.Context, string) (vault.Status, error)
	VaultTokenSource          func(ctx context.Context, topicID, grantID string, accessEpoch uint64) (gcp.Token, error)
	SecretTokenSource         func(ctx context.Context, topicID, grantID string, accessEpoch uint64) (gcp.Token, error)
	RegistryTokenSource       func(ctx context.Context, topicID, host string, accessEpoch uint64) (gcp.Token, error)
	GoldenRegistryTokenSource func(ctx context.Context, projectID int64, host string) (gcp.Token, error)
	VaultNetworkReporter      func(ctx context.Context, topicID string, generation uint64, operationID, incarnation string, hosts []string) error
	// VaultTerraformSource asks hubd to render a topic's IAM Terraform. Its
	// refusals carry hubd's status and message to the guest caller.
	VaultTerraformSource func(ctx context.Context, topicID string) ([]vault.TerraformFile, error)
)

// UseVault wires the hub-owned approval and issuance callbacks before serving.
func (n *Node) UseVault(profiles VaultProfilesSource, token VaultTokenSource, secret SecretTokenSource, registry RegistryTokenSource, network VaultNetworkReporter) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.vaultProfiles, n.vaultToken, n.vaultSecret = profiles, token, secret
	n.vaultRegistry, n.vaultNetwork = registry, network
}

// UseGoldenRegistryToken wires the project-scoped registry broker before serving.
func (n *Node) UseGoldenRegistryToken(source GoldenRegistryTokenSource) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.vaultGoldenRegistry = source
}

// UseVaultTerraform wires hubd's Terraform rendering before serving. Only an
// enrolled node has one, whatever its sandbox support.
func (n *Node) UseVaultTerraform(source VaultTerraformSource) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.vaultTerraform = source
}

// TopicVaultTerraform renders the IAM Terraform for a sandbox guest process
// holding the topic's Vault bearer; hubd composes the topic's current
// effective configuration. The bearer alone names the topic.
func (n *Node) TopicVaultTerraform(ctx context.Context, bearer string) ([]vault.TerraformFile, error) {
	caller, err := n.captureVaultCaller(bearer)
	if err != nil {
		return nil, err
	}
	files, err := n.renderTerraform(ctx, caller.topic)
	if err != nil {
		return nil, err
	}
	// Caller validation after the hub round trip: a reset or stopped topic gets no result.
	if err := n.revalidateVaultCaller(caller, nil); err != nil {
		return nil, err
	}
	return files, nil
}

func (n *Node) renderTerraform(ctx context.Context, topic string) ([]vault.TerraformFile, error) {
	n.mu.Lock()
	render := n.vaultTerraform
	n.mu.Unlock()
	if render == nil { // An unenrolled node has no hubd to compose the configuration.
		return nil, ErrTerraformUnwired
	}
	files, err := render(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("render Terraform through hubd: %w", err)
	}
	return files, nil
}

// MintGoldenVaultBearer binds a registry-only caller to this node and project.
// The builder must release it when the build ends, including cancellation.
func (n *Node) MintGoldenVaultBearer(projectID int64) (string, func(), error) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if n.vaultStopped || projectID <= 0 { // Stopped nodes and absent projects cannot create callers.
		return "", nil, ErrVaultUnauthorized
	}
	var secret [vaultCredentialBytes]byte
	_, _ = rand.Read(secret[:])
	bearer := "vlg_" + hex.EncodeToString(secret[:])
	if n.goldenVaultBearers == nil { // Allocate ephemeral bindings on the first builder, not for topic-only nodes.
		n.goldenVaultBearers = make(map[string]int64)
	}
	n.goldenVaultBearers[bearer] = projectID
	return bearer, func() {
		n.prepMu.Lock()
		defer n.prepMu.Unlock()
		delete(n.goldenVaultBearers, bearer)
	}, nil
}

func (n *Node) goldenRegistryToken(ctx context.Context, bearer string, project int64, host string) (gcp.Token, error) {
	n.mu.Lock()
	issue := n.vaultGoldenRegistry
	n.mu.Unlock()
	if issue == nil { // An unwired broker cannot issue registry credentials.
		return gcp.Token{}, ErrVaultUnavailable
	}
	token, err := issue(ctx, project, host)
	n.prepMu.Lock()
	current := !n.vaultStopped && n.goldenVaultBearers[bearer] == project
	n.prepMu.Unlock()
	if !current { // A completed or cancelled build cannot receive an in-flight token.
		return gcp.Token{}, ErrVaultUnauthorized
	}
	if errors.Is(err, vault.ErrRegistryWithdrawn) {
		return gcp.Token{}, ErrVaultDenied
	}
	if err != nil {
		return gcp.Token{}, ErrVaultUnavailable
	}
	return token, nil
}

func ensureVaultIncarnationLocked(p *sandboxPrep) {
	if p.vaultIncarnation == "" {
		p.vaultIncarnation = newID("vmi")
	}
}

// vaultLaunchEpoch observes hubd's durable archive fence for each new process.
// The RPC runs outside prepMu; the launch rechecks preparation identity and
// installs this epoch under its final publication lock. An empty selection does
// not block a launch, so later grants work without restarting the harness.
func (n *Node) vaultLaunchEpoch(ctx context.Context, topic string) (uint64, error) {
	n.mu.Lock()
	fetch := n.vaultProfiles
	n.mu.Unlock()
	if fetch == nil { // A node without a broker cannot authorize any vault request.
		return 0, nil
	}
	status, err := fetch(ctx, topic)
	if err != nil {
		return 0, ErrVaultUnavailable
	}
	if status.Archived { // New callers cannot acquire an archive's current epoch.
		return 0, fmt.Errorf("%w: the sandbox topic is archived", ErrInvalid)
	}
	return status.AccessEpoch, nil
}

// vaultCredentialLocked belongs to the VM preparation, never to a terminal. A
// replacement preparation (including a same-generation restart) loses the old
// binding. Reattached VMs receive a fresh binding on their first new launch.
// Caller holds prepMu, through publication of the process receiving the
// token or, where that publication is a guest exec (EnsureGuestSSHD), with
// the reason it is safe to release it earlier documented at the call.
func (n *Node) vaultCredentialLocked(p *sandboxPrep, epoch uint64) (string, error) {
	if n.vaultStopped { // Node shutdown must not mint a new caller identity.
		return "", ErrVaultUnauthorized
	}
	if epoch < p.vaultAccessEpoch { // A slower launch cannot roll back a newer observed archive fence.
		return "", ErrVaultUnauthorized
	}
	if p.vaultCredential == "" || p.vaultAccessEpoch != epoch {
		ensureVaultIncarnationLocked(p)
		var secret [vaultCredentialBytes]byte
		_, _ = rand.Read(secret[:]) // crypto/rand.Read cannot fail on supported Go platforms.
		p.vaultCredential = "vlt_" + hex.EncodeToString(secret[:])
		p.vaultAccessEpoch = epoch
	}
	return p.vaultCredential, nil
}

func usableVaultProfiles(status vault.Status) []vault.Grant {
	profiles := []vault.Grant{}
	if !status.Enabled || status.Archived { // Hub's master/lifecycle gate applies to agent access only.
		return profiles
	}
	for _, grant := range status.Grants {
		if grant.Kind == vault.AgentGrant && !grant.Retired {
			profiles = append(profiles, grant)
		}
	}
	return profiles
}

type vaultCaller struct {
	topic       string
	preparation *sandboxPrep
	generation  uint64
	incarnation string
	accessEpoch uint64
	bearer      string
}

// captureVaultCaller snapshots local identity without retaining a lifecycle lock
// over the hub RPC. Every response is checked against this snapshot before use.
func (n *Node) captureVaultCaller(bearer string) (vaultCaller, error) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if n.vaultStopped || bearer == "" { // An absent or stopped caller has no topic.
		return vaultCaller{}, ErrVaultUnauthorized
	}
	for topic, p := range n.prep {
		if p.status == prepReady && p.vaultCredential != "" &&
			subtle.ConstantTimeCompare([]byte(p.vaultCredential), []byte(bearer)) == 1 {
			return vaultCaller{
				topic: topic, preparation: p, generation: p.generation,
				incarnation: p.vaultIncarnation, accessEpoch: p.vaultAccessEpoch, bearer: bearer,
			}, nil
		}
	}
	return vaultCaller{}, ErrVaultUnauthorized
}

func (n *Node) revalidateVaultCaller(caller vaultCaller, status *vault.Status) error {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	p := n.prep[caller.topic]
	// The caller may have been invalidated, reset, deleted or stopped while the
	// RPC was in flight. In particular, generation equality alone is not identity.
	if n.vaultStopped || p != caller.preparation || p.status != prepReady ||
		p.generation != caller.generation || p.vaultIncarnation != caller.incarnation ||
		p.vaultAccessEpoch != caller.accessEpoch ||
		subtle.ConstantTimeCompare([]byte(p.vaultCredential), []byte(caller.bearer)) != 1 {
		return ErrVaultUnauthorized
	}
	if status != nil && (status.Archived || status.AccessEpoch != caller.accessEpoch) {
		// This response only retires the stale caller. It never issues that caller
		// a replacement bearer or upgrades the epoch sent to the token broker.
		p.vaultCredential = ""
		if status.AccessEpoch > p.vaultAccessEpoch {
			p.vaultAccessEpoch = status.AccessEpoch
		}
		return ErrVaultUnauthorized
	}
	return nil
}

// VaultProfiles returns live usable agent grants for the bearer-bound topic.
func (n *Node) VaultProfiles(ctx context.Context, bearer string) ([]vault.Grant, error) {
	caller, err := n.captureVaultCaller(bearer)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	fetch := n.vaultProfiles
	n.mu.Unlock()
	if fetch == nil { // A node without the hub callback cannot authorize callers.
		return nil, ErrVaultUnavailable
	}
	status, err := fetch(ctx, caller.topic)
	profiles := usableVaultProfiles(status)
	var observed *vault.Status
	if err == nil {
		observed = &status
	}
	if stale := n.revalidateVaultCaller(caller, observed); stale != nil {
		return nil, stale
	}
	if err != nil {
		return nil, ErrVaultUnavailable
	}
	return profiles, nil
}

// VaultToken never accepts a guest-selected topic or identity. Both this local
// check and hubd's issuance check use live approvals; no source credential rests
// on the node. An archive between the status read and mint is fenced at hubd by
// the captured caller epoch. Upstream bodies/errors are not returned to guests.
func (n *Node) VaultToken(ctx context.Context, bearer, grantID string) (gcp.Token, error) {
	caller, err := n.captureVaultCaller(bearer)
	if err != nil {
		return gcp.Token{}, err
	}
	n.mu.Lock()
	profiles, issue := n.vaultProfiles, n.vaultToken
	n.mu.Unlock()
	if profiles == nil || issue == nil { // Unwired callers cannot mint credentials.
		return gcp.Token{}, ErrVaultUnavailable
	}
	status, err := profiles(ctx, caller.topic)
	var observed *vault.Status
	if err == nil {
		observed = &status
	}
	if stale := n.revalidateVaultCaller(caller, observed); stale != nil {
		return gcp.Token{}, stale
	}
	if err != nil {
		return gcp.Token{}, ErrVaultUnavailable
	}
	if !slices.ContainsFunc(usableVaultProfiles(status), func(g vault.Grant) bool { return g.ID == grantID }) {
		return gcp.Token{}, ErrVaultDenied
	}
	token, err := issue(ctx, caller.topic, grantID, caller.accessEpoch)
	if stale := n.revalidateVaultCaller(caller, nil); stale != nil {
		return gcp.Token{}, stale
	}
	if err != nil {
		return gcp.Token{}, ErrVaultUnavailable
	}
	return token, nil
}

// VaultRegistryToken answers the guest's Docker credential helper for one
// registry authority. The guest names the host and nothing else: the topic
// comes from its bearer, and the identity from the operator's approval.
//
// The approval gate is the build grant's, not the agent master switch's — a
// registry mapping is approved on its own row — plus the one thing that makes
// it a guest credential at all: Guest. A mapping approved for the node's image
// build alone denies here, which is the whole point of the flag.
func (n *Node) VaultRegistryToken(ctx context.Context, bearer, host string) (gcp.Token, error) {
	n.prepMu.Lock()
	project := n.goldenVaultBearers[bearer]
	stopped := n.vaultStopped
	n.prepMu.Unlock()
	if project != 0 && !stopped { // Only a live builder bearer selects project authority.
		authority, err := vault.ExactGrantHost(host)
		if err != nil {
			return gcp.Token{}, fmt.Errorf("%w: %w", ErrVaultDenied, err)
		}
		return n.goldenRegistryToken(ctx, bearer, project, authority)
	}
	caller, err := n.captureVaultCaller(bearer)
	if err != nil {
		return gcp.Token{}, err
	}
	// The guest's spelling is never the authority: canonicalize it here, the
	// same way hubd will, so no caller reaches a grant by a host it invented.
	authority, err := vault.ExactGrantHost(host)
	if err != nil {
		return gcp.Token{}, fmt.Errorf("%w: %w", ErrVaultDenied, err)
	}
	n.mu.Lock()
	profiles, issue := n.vaultProfiles, n.vaultRegistry
	n.mu.Unlock()
	if profiles == nil || issue == nil { // Unwired callers cannot mint credentials.
		return gcp.Token{}, ErrVaultUnavailable
	}
	status, err := profiles(ctx, caller.topic)
	var observed *vault.Status
	if err == nil {
		observed = &status
	}
	if stale := n.revalidateVaultCaller(caller, observed); stale != nil {
		return gcp.Token{}, stale
	}
	if err != nil {
		return gcp.Token{}, ErrVaultUnavailable
	}
	if !slices.ContainsFunc(status.Grants, func(g vault.Grant) bool {
		return g.Kind == vault.BuildGrant && g.Guest && !g.Retired &&
			vault.CanonicalRegistryHost(g.Host) == authority
	}) {
		return gcp.Token{}, ErrVaultDenied
	}
	token, err := issue(ctx, caller.topic, authority, caller.accessEpoch)
	if stale := n.revalidateVaultCaller(caller, nil); stale != nil {
		return gcp.Token{}, stale
	}
	if errors.Is(err, vault.ErrRegistryWithdrawn) {
		// The hub disagrees with the status this node just read: the approval is
		// gone, so the guest is told there is no credential rather than to retry.
		return gcp.Token{}, ErrVaultDenied
	}
	if err != nil {
		return gcp.Token{}, ErrVaultUnavailable
	}
	return token, nil
}

// composeVaultNetwork reads only approved agent hosts, never provisioning
// config. Existing project/catalog/overlay rules retain their independent grant.
//
// The same read fills the topic's approved guest registry authorities, which
// are not a vault network contribution — they are not reported as applied
// policy and no agent profile opens them — but do open their own egress and
// configure the guest's Docker credential helper. One read, because they are
// one approval.
func (n *Node) composeVaultNetwork(ctx context.Context, topic string, cfg *sandbox.Config, p *sandboxPrep) bool {
	n.mu.Lock()
	fetch := n.vaultProfiles
	n.mu.Unlock()
	p.vaultHosts = []string{}
	cfg.GuestRegistries = nil
	if fetch == nil { // Nodes without a broker integration add no vault policy.
		return true
	}
	status, err := fetch(ctx, topic)
	if err != nil {
		n.failPrep(topic, p, "could not read approved cloud network policy from the hub")
		return false
	}
	for _, grant := range usableVaultProfiles(status) {
		p.vaultHosts = append(p.vaultHosts, grant.Network.Allow...)
	}
	slices.Sort(p.vaultHosts)
	p.vaultHosts = slices.Compact(p.vaultHosts)
	cfg.Network.Allow = append(cfg.Network.Allow, p.vaultHosts...)
	// Archived topics issue nothing, so a guest of one is configured for nothing.
	if !status.Archived {
		for _, grant := range status.Grants {
			if grant.Kind == vault.BuildGrant && grant.Guest && !grant.Retired {
				cfg.GuestRegistries = append(cfg.GuestRegistries, grant.Host)
			}
		}
	}
	slices.Sort(cfg.GuestRegistries)
	cfg.GuestRegistries = slices.Compact(cfg.GuestRegistries)
	return true
}

// reportVaultNetwork runs only after the manager accepted this boot's policy.
// Failure is an explicit failed preparation, so the hub never receives a false
// ready with unrecorded applied state.
func (n *Node) reportVaultNetwork(ctx context.Context, topic string, p *sandboxPrep) bool {
	n.mu.Lock()
	report := n.vaultNetwork
	n.mu.Unlock()
	if report == nil { // No broker integration means no applied-state consumer.
		return true
	}
	n.prepMu.Lock()
	if n.prep[topic] != p || n.vaultStopped { // A superseded preparation cannot publish policy.
		n.prepMu.Unlock()
		return false
	}
	ensureVaultIncarnationLocked(p)
	generation, operationID, incarnation := p.generation, p.vaultOperationID, p.vaultIncarnation
	n.prepMu.Unlock()
	if err := report(ctx, topic, generation, operationID, incarnation, slices.Clone(p.vaultHosts)); err != nil {
		n.failPrep(topic, p, "could not report applied cloud network policy to the hub")
		return false
	}
	return true
}
