package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

func (a *API) showTopicVault(w http.ResponseWriter, r *http.Request) {
	status, err := a.Store.TopicVault(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, status)
}

type replaceTopicVaultRequest struct {
	Revision  int64           `json:"revision"`
	Selection vault.Selection `json:"selection"`
}

// replaceTopicVault checks new or changed grants before storing the approved
// snapshots. Only the store write is serialized with issuance.
func (a *API) replaceTopicVault(w http.ResponseWriter, r *http.Request) {
	var asked replaceTopicVaultRequest
	if !read(w, r, &asked) {
		return
	}
	// Reject invalid caller revisions before interpreting a mismatch as stale.
	if err := store.ValidateVaultRevision(asked.Revision); err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	ctx, topicID := r.Context(), r.PathValue("topicId")
	current, err := a.Store.TopicVault(ctx, topicID)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	// Stale caller input cannot reuse an approval from the wrong revision.
	if current.Revision != asked.Revision {
		a.vaultFailure(w, r, store.ErrVaultRevision)
		return
	}
	grants, err := asked.Selection.ApprovedGrants()
	if err != nil {
		a.vaultFailure(w, r, fmt.Errorf("%w: %w", store.ErrVaultInvalid, err))
		return
	}
	// Only an unchanged current approval skips validation; retired grants
	// are issuance evidence, not approvals that can be restored.
	changed := slices.DeleteFunc(grants, func(grant vault.Grant) bool {
		return slices.ContainsFunc(current.Grants, func(old vault.Grant) bool {
			return !old.Retired && old.SameIdentity(grant)
		})
	})
	if len(changed) > 0 {
		topic, exists, err := a.Store.FindTopic(ctx, topicID)
		if err != nil {
			a.vaultFailure(w, r, err)
			return
		}
		// A topic can disappear after the status read. Ad-hoc topics cannot
		// add cloud grants and should not contact the node to validate them.
		if !exists {
			a.vaultFailure(w, r, store.ErrVaultDenied)
			return
		}
		if topic.ProjectID == 0 {
			a.vaultFailure(w, r, fmt.Errorf("%w: ad-hoc topics cannot have vault approvals", store.ErrVaultInvalid))
			return
		}
		stamp, _, err := a.effectiveConfig(ctx, topic)
		if err != nil {
			// The Topic Vault screen reserves conflict responses for stale revisions.
			auth.WriteJSON(w, http.StatusBadGateway, auth.Problem{Error: fmt.Sprintf("Could not check Vault grants against the topic's sandbox configuration: %v", err)})
			return
		}
		// The successful composition read is the approval boundary, not the commit.
		if err := checkVaultGrants(stamp, changed); err != nil {
			a.vaultFailure(w, r, err)
			return
		}
	}
	// The write fences the Vault revision, not edits to the configuration.
	a.googleMu.Lock()
	status, err := a.Store.ReplaceTopicVault(ctx, topicID, asked.Revision, asked.Selection)
	a.googleMu.Unlock()
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, status)
}

func (a *API) createVaultConfig(ctx context.Context, req CreateTopicRequest) (*protocol.EffectiveSandboxConfig, error) {
	node, connected := a.Nodes.Get(req.NodeID)
	// New approvals must have a reachable checkout to validate against.
	if !connected {
		return nil, errors.New("the selected node is not connected")
	}
	project, source, err := a.projectSandboxSource(ctx, req.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.composeProjectSandbox(ctx, node, project, strings.TrimSpace(req.Dir), source)
}

func checkVaultGrants(stamp *protocol.EffectiveSandboxConfig, grants []vault.Grant) error {
	// Decode matches the probe: it leaves injection hosts in secrets.allow
	// rather than copying them into the integration returned for approval.
	cfg, err := sandbox.Decode(stamp.YAML)
	if err != nil {
		return fmt.Errorf("decode composed sandbox configuration: %w", err)
	}
	if err := vault.CheckDeclaredGrants(grants, cfg.Integrations); err != nil {
		return fmt.Errorf("%w: %w", store.ErrVaultInvalid, err)
	}
	return nil
}

func (a *API) vaultOwner(w http.ResponseWriter, r *http.Request, topic string) (string, bool) {
	nodeID, overTunnel := nodes.Reporting(r.Context())
	if !overTunnel {
		// Only the owning node's authenticated tunnel carries cloud-delivery requests.
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "Cloud credentials require the node's tunnel"})
		return "", false
	}
	found, exists, err := a.Store.FindTopic(r.Context(), topic)
	if err != nil {
		a.fail(w, r, "could not read cloud topic", err)
		return "", false
	}
	if !exists || found.NodeID != nodeID {
		// Hide other nodes' topics.
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "No sandbox topic on this node"})
		return "", false
	}
	return nodeID, true
}

func (a *API) nodeVaultProfiles(w http.ResponseWriter, r *http.Request) {
	topic := r.URL.Query().Get("topic")
	if _, ok := a.vaultOwner(w, r, topic); !ok {
		return
	}
	status, err := a.Store.TopicVault(r.Context(), topic)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, status)
}

func (a *API) nodeVaultToken(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		TopicID     string `json:"topicId"`
		GrantID     string `json:"grantId"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}
	if !read(w, r, &asked) {
		return
	}
	nodeID, ok := a.vaultOwner(w, r, asked.TopicID)
	if !ok {
		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	grant, err := a.Store.ResolveAgentVaultGrant(r.Context(), nodeID, asked.TopicID, asked.GrantID, asked.AccessEpoch)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	token, err := a.mintVaultCredential(r.Context(), grant, gcp.RuntimeLifetime)
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	if err := a.Store.RecordVaultIssuedExpiry(r.Context(), asked.TopicID, grant.ID, token.ExpiresAt); err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, token)
}

// secretLifetime is how long a minted secret value is good for. The node
// re-mints on a running VM well before it ends, so a short lifetime costs a
// sweep rather than a terminal.
const secretLifetime = time.Hour

// nodeSecretToken mints the value behind one approved minted secret. It is
// nodeVaultToken's shape with one difference that matters to the node: a
// refusal here has to say whether the approval is gone or the hub merely could
// not reach Google, because the first withdraws the secret from a running VM
// and the second leaves the current value serving. The answer is the status —
// 404 for an approval that is no longer current, every other code transient —
// so the node never reads an error's words.
func (a *API) nodeSecretToken(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		TopicID     string `json:"topicId"`
		GrantID     string `json:"grantId"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}
	if !read(w, r, &asked) {
		return
	}
	nodeID, ok := a.vaultOwner(w, r, asked.TopicID)
	if !ok {
		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	grant, err := a.Store.ResolveSecretVaultGrant(r.Context(), nodeID, asked.TopicID, asked.GrantID, asked.AccessEpoch)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	token, err := a.mintVaultCredential(r.Context(), grant, secretLifetime)
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	if err := a.Store.RecordVaultIssuedExpiry(r.Context(), asked.TopicID, grant.ID, token.ExpiresAt); err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, token)
}

// guestRegistryLifetime is how long a guest Docker pull's registry token is
// good for. A pull asks for one when it starts and never renews it, so this is
// the longest pull the credential survives rather than a cache.
const guestRegistryLifetime = time.Hour

// nodeRegistryToken mints the credential behind one guest Docker pull. The node
// names the topic and the exact registry authority its guest asked for, and
// gets a token minted from that mapping's approved service account, or nothing.
//
// It is deliberately not the /registry-credential route, which serves the hub's
// own preparation: that one is fenced by the lifecycle operation the node is
// executing, and a guest pull has no operation to be fenced by — it happens
// whenever the agent runs `docker pull`. So this is nodeVaultToken's shape
// instead, fenced by the caller's archive epoch, and it reaches only approved,
// non-retired build grants carrying guest access. The operator's static Hub
// registry credentials are not read here on any path: they are the hub's own
// pull credentials, and this route has no branch that could return one.
func (a *API) nodeRegistryToken(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		TopicID     string `json:"topicId"`
		Host        string `json:"host"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}
	if !read(w, r, &asked) {
		return
	}
	nodeID, ok := a.vaultOwner(w, r, asked.TopicID)
	if !ok {
		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	grant, err := a.Store.ResolveGuestRegistryVaultGrant(r.Context(), nodeID, asked.TopicID, asked.Host, asked.AccessEpoch)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	token, err := a.mintVaultCredential(r.Context(), grant, guestRegistryLifetime)
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	if err := a.Store.RecordVaultIssuedExpiry(r.Context(), asked.TopicID, grant.ID, token.ExpiresAt); err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, token)
}

// nodeGoldenRegistryToken authorizes a project builder through this node's
// authenticated tunnel, never through an operator or a borrowed topic bearer.
func (a *API) nodeGoldenRegistryToken(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		ProjectID int64  `json:"projectId"`
		Host      string `json:"host"`
	}
	if !read(w, r, &asked) {
		return
	}
	nodeID, ok := nodes.Reporting(r.Context())
	if !ok { // Project credential requests require the authenticated node tunnel.
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "Cloud credentials require the node's tunnel"})
		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	chosen, err := a.Store.ResolveGoldenRegistryVaultGrant(r.Context(), nodeID, asked.ProjectID, asked.Host)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	token, err := a.mintVaultCredential(r.Context(), chosen.Grant, guestRegistryLifetime)
	if err != nil {
		a.googleFailure(w, r, err)
		return
	}
	if err := a.Store.RecordVaultIssuedExpiry(r.Context(), chosen.TopicID, chosen.Grant.ID, token.ExpiresAt); err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	current, err := a.Store.ResolveGoldenRegistryVaultGrant(r.Context(), nodeID, asked.ProjectID, asked.Host)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	if current.Grant.ID != chosen.Grant.ID || current.AccessEpoch != chosen.AccessEpoch {
		// Archiving and unarchiving during mint must not upgrade the captured epoch.
		a.vaultFailure(w, r, store.ErrVaultDenied)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, token)
}

// mintVaultCredential runs under googleMu. Callers resolve their approval first
// and commit issuance evidence (including a final build-operation fence) before delivery.
func (a *API) mintVaultCredential(parent context.Context, grant vault.Grant, lifetime time.Duration) (gcp.Token, error) {
	ctx, cancel := context.WithTimeout(parent, upstreamTimeout)
	defer cancel()
	operator, err := a.googleAccessToken(ctx)
	if err != nil {
		return gcp.Token{}, fmt.Errorf("read cloud source authorization: %w", err)
	}
	token, err := a.googleClient().Impersonate(ctx, operator, grant.GCP.ServiceAccount, lifetime)
	if err != nil {
		return gcp.Token{}, fmt.Errorf("impersonate approved cloud identity: %w", err)
	}
	return token, nil
}

func (a *API) nodeVaultNetworkApplied(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		TopicID     string   `json:"topicId"`
		Generation  uint64   `json:"generation"`
		OperationID string   `json:"operationId"`
		Incarnation string   `json:"incarnation"`
		Hosts       []string `json:"hosts"`
	}
	if !read(w, r, &asked) {
		return
	}
	nodeID, ok := a.vaultOwner(w, r, asked.TopicID)
	if !ok {
		return
	}
	if err := a.Store.RecordVaultNetworkApplied(r.Context(), nodeID, asked.TopicID, asked.Generation, asked.OperationID, asked.Incarnation, asked.Hosts); err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Refusals of nodeVaultTerraform. Each answers 422 with its message, which the
// node relays to the CLI unchanged.
const (
	terraformNeedsProject = "Terraform generation requires a topic with a project"
	terraformNoConfig     = "No sandbox configuration in the checkout or hub"
	terraformNoOutputs    = "No terraform.output entries in the configuration"
	terraformNoGoogle     = "Connect a Google account in the hub before generating Terraform"
)

// nodeVaultTerraform renders the IAM Terraform for one of the calling node's
// topics from the topic's current effective configuration:
// the checkout file read on the node, the project's hub layer and the catalog
// defaults. The connected Google account's email receives the Token Creator
// binding. The answer holds every file with its configured terraform.output
// path; the caller writes them into its checkout.
func (a *API) nodeVaultTerraform(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	var asked vault.TerraformRequest
	if !read(w, r, &asked) {
		return
	}
	// Not vaultOwner: generation needs no cloud credential.
	topic, ok := a.nodeTopic(w, r, nodeID, asked.TopicID)
	if !ok {
		return
	}
	// Ad-hoc topics are offered no cloud integrations (ADR 0042).
	if topic.ProjectID == 0 {
		auth.WriteJSON(w, http.StatusUnprocessableEntity, auth.Problem{Error: terraformNeedsProject})
		return
	}
	node, connected := a.Nodes.Get(nodeID)
	// The caller's tunnel can drop or be replaced between authentication and
	// the checkout read back to that node.
	if !connected {
		auth.WriteJSON(w, http.StatusServiceUnavailable, auth.Problem{Error: "The topic's node is not connected to this hub"})
		return
	}
	stamp, _, err := a.effectiveConfigOnNode(r.Context(), topic, node)
	switch {
	case errors.Is(err, errNoSandboxConfiguration):
		auth.WriteJSON(w, http.StatusUnprocessableEntity, auth.Problem{Error: terraformNoConfig})
		return
	case errors.Is(err, errSandboxConfiguration), errors.Is(err, errRepositorySource):
		auth.WriteJSON(w, http.StatusUnprocessableEntity, auth.Problem{Error: err.Error()})
		return
	case err != nil:
		a.fail(w, r, "Could not compose the topic's sandbox configuration", err)
		return
	}
	// The composition exposes only its encoded stamp; decode it back into the
	// configuration it was encoded from.
	cfg, err := sandbox.Decode(stamp.YAML)
	if err != nil {
		a.fail(w, r, "Could not decode the composed sandbox configuration", err)
		return
	}
	google, err := a.Store.GoogleStatus(r.Context())
	if err != nil {
		a.fail(w, r, "Could not read the Google connection", err)
		return
	}
	// Only the recorded email is used, so a connection that needs reconnecting
	// still serves; a disconnected one has no email.
	if google.Email == "" {
		auth.WriteJSON(w, http.StatusUnprocessableEntity, auth.Problem{Error: terraformNoGoogle})
		return
	}
	files, err := vault.RenderTerraform(cfg.Integrations, google.Email)
	if err != nil {
		auth.WriteJSON(w, http.StatusUnprocessableEntity, auth.Problem{Error: err.Error()})
		return
	}
	if len(files) == 0 {
		auth.WriteJSON(w, http.StatusUnprocessableEntity, auth.Problem{Error: terraformNoOutputs})
		return
	}
	auth.WriteJSON(w, http.StatusOK, vault.TerraformResult{Files: files})
}

func (a *API) vaultFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrVaultDenied):
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: store.ErrVaultDenied.Error()})
	case errors.Is(err, store.ErrVaultInvalid):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	case errors.Is(err, store.ErrVaultRevision):
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: store.ErrVaultRevision.Error()})
	default:
		a.fail(w, r, "Could not update cloud integrations", err)
	}
}

// nodeTopic resolves a topic a node names, answering 404 for one it does not
// run.
func (a *API) nodeTopic(w http.ResponseWriter, r *http.Request, nodeID, topicID string) (store.Topic, bool) {
	topic, found, err := a.Store.FindTopic(r.Context(), topicID)
	if err != nil {
		a.fail(w, r, "could not read the topic", err)

		return store.Topic{}, false
	}
	// Caller validation: a node reads only the topics it runs, and another
	// node's topic is answered exactly as a missing one.
	if !found || topic.NodeID != nodeID {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic on this node"})

		return store.Topic{}, false
	}

	return topic, true
}
