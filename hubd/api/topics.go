package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/hubd/knowndomains"
	"github.com/SvenAndBits/distributed-sbx/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/protocol"
	"github.com/SvenAndBits/distributed-sbx/vault"
)

// Topics, which are the hub's.
//
// A topic is a piece of work an operator is paying attention to. What the node
// keeps is the topic id every terminal and sandbox carries, which it stores and
// never interprets.

// CreateTopicRequest is the body of POST /api/topics.
type CreateTopicRequest struct {
	// RequestID identifies one operator attempt across a lost HTTP response. An
	// exact retry recovers the committed topic; reusing it for different input
	// is a conflict.
	RequestID string `json:"requestId"`
	NodeID    string `json:"nodeId"`
	// Name is optional. A topic nobody named takes the name of its repository
	// or directory.
	Name string `json:"name"`
	// ProjectID is the hub-local project key, or zero for an ad-hoc topic.
	ProjectID int64 `json:"projectId"`
	// Repo is resolved display metadata, never accepted as application identity.
	Repo string `json:"-"`
	// Dir is the project checkout on the node. Required for a project topic;
	// an ad-hoc topic accepts no host path, starts in the guest's home and uses
	// the hub-wide ad-hoc configuration.
	Dir string `json:"dir,omitempty"`
	// Docker is whether this topic runs the managed Docker engine.
	// Absent disables Docker for ad-hoc sandboxes; projects use the hub-wide
	// default the storage settings screen owns: the
	// dialog offers that default and sends a value only where the operator
	// chose otherwise for this topic.
	Docker *bool           `json:"docker,omitempty"`
	Vault  vault.Selection `json:"vault,omitzero"`
	// Fleet names the machines explicitly shared with this topic at creation.
	// Each begins with Require approval; absent machines remain denied.
	Fleet []string `json:"fleet,omitempty"`
	// MCP enables hub tools in this sandbox.
	MCP bool `json:"mcp,omitempty"`
	// ClaudeDesktop opens the destinations Claude Desktop's own Claude Code
	// reaches, as ordinary egress with no credential (IDL 0114). Absent is
	// on; false closes them for this topic.
	ClaudeDesktop *bool `json:"claudeDesktop,omitempty"`
	// MCPOverrides names explicit tool levels; only inherited-level differences
	// become live override rows, while the exact request is retained for retries.
	MCPOverrides map[string]string `json:"mcpOverrides,omitempty"`
	// ImageTag is the combined default sandbox image version this topic is
	// pinned to for the whole of its life. Absent takes the current version,
	// which the hub resolves here from the registry; a named one has to be a
	// version the registry publishes. Every topic carries one, even one whose
	// project declares an image of its own — the pin is the topic's, and what
	// boots is the project's business.
	ImageTag string `json:"imageTag,omitempty"`
}

// nodeRunsSandboxes refuses a topic for a node whose sandbox capability, asked
// from its /health as the New topic dialog asks it, is not healthy: every
// topic runs in a sandbox, and such a node refuses the preparation. An
// unknown capability — a node that is not connected or did not answer — is
// not refused, as the dialog does not refuse a connected node whose health is
// unknown, and creation records durable intent for a node that is away.
func (a *API) nodeRunsSandboxes(w http.ResponseWriter, r *http.Request, record store.Node) bool {
	connected, ok := a.Nodes.Get(record.ID)
	if !ok {
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), nodeTimeout)
	defer cancel()
	var health protocol.Health
	if err := a.ask(ctx, connected, "/health", &health); err != nil {
		a.log().Warn("could not read a node's sandbox capability for a topic creation", "node", record.ID, "error", err)
		return true
	}
	if health.Sandbox.Healthy {
		return true
	}
	name := record.DisplayName
	if name == "" {
		name = record.Name
	}
	reason := health.Sandbox.Reason
	if reason == "" {
		reason = "it reports no reason"
	}
	// Caller validation: the same refusal the dialog draws as "no sandbox".
	auth.WriteJSON(w, http.StatusConflict, auth.Problem{
		Error: fmt.Sprintf("could not create a topic on node %s because it cannot run sandboxes: %s", name, reason),
	})
	return false
}

// RenameTopicRequest is the body of PATCH /api/topics/{id}.
type RenameTopicRequest struct {
	Name string `json:"name"`
}

type ProjectTopic struct {
	protocol.Topic
	ProjectID int64 `json:"projectId"`
}

type TopicCreateAccepted struct {
	Topic     ProjectTopic            `json:"topic"`
	Lifecycle protocol.TopicLifecycle `json:"lifecycle"`
}

// createTopic records a piece of work on a node.
//
// Every topic runs in a sandbox and owns a durable lifecycle, so create
// persists the topic, its lifecycle and the initial prepare operation in one
// transaction and answers 202 with the snapshot; delivering the operation to
// the node is detached and cannot delay or change that answer. A body naming
// a placement is refused as an unknown field.
//
// Creation asks the node whether it can run sandboxes and composes the project
// configuration to check any Vault grants, but does not repeat the dialog's
// project probe.
func (a *API) createTopic(w http.ResponseWriter, r *http.Request) {
	var req CreateTopicRequest
	if !readKnownFields(w, r, &req) {
		return
	}
	req.RequestID = strings.TrimSpace(req.RequestID)
	initialMCP, err := a.initialTopicMCP(r.Context(), req.MCP, req.MCPOverrides)
	if err != nil {
		if errors.Is(err, store.ErrInvalidMCPOverride) {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		} else {
			a.fail(w, r, "could not validate initial MCP settings", err)
		}
		return
	}
	// Caller validation: zero is an ad-hoc topic; negative IDs cannot identify projects.
	if req.ProjectID < 0 {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "projectId must be a positive integer or zero"})
		return
	}
	vaultGrants, err := req.Vault.ApprovedGrants()
	if err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	if req.ProjectID == 0 && (req.Vault.Enabled || len(req.Vault.Profiles) > 0 ||
		len(req.Vault.Registries) > 0 || len(req.Vault.Secrets) > 0) {
		// Caller validation: cloud grants require a project-backed sandbox.
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "Cloud integrations require a project-backed sandbox topic"})
		return
	}
	if req.RequestID == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "a topic creation needs a request id"})
		return
	}

	if req.NodeID == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "a topic needs a node"})

		return
	}

	// And one this hub has. A topic on a machine that is not enrolled is a row
	// nothing can reach: the overview lists topics per node and skips the ones
	// whose node it does not know, so it would never be drawn, never deleted
	// from the row it does not have, and never taken by forgetting a node that
	// does not exist.
	node, err := a.Store.Node(r.Context(), req.NodeID)
	if err != nil {
		a.fail(w, r, "could not read that node", err)

		return
	}
	if node == nil {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such node"})

		return
	}
	// Caller validation: an ad-hoc sandbox must never carry a host path.
	if req.ProjectID == 0 {
		if req.Dir != "" {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "an ad-hoc sandbox topic takes no host directory"})
			return
		}
	} else if strings.TrimSpace(req.Dir) == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a project topic needs its checkout directory"})

		return
	}
	if req.ProjectID != 0 {
		project, err := a.Store.Project(r.Context(), req.ProjectID)
		if err != nil {
			a.projectConfigError(w, r, err)
			return
		}
		req.Repo = project.Namespace
	}

	// The version is settled after the request id is looked up, not before: a
	// retry of a create that already committed must answer with the topic it
	// committed, and asking the registry again could refuse — a cold cache and
	// a registry that will not answer — a topic that exists.
	committed, retried, err := a.Store.TopicByCreateRequest(r.Context(), req.RequestID)
	if err != nil {
		a.fail(w, r, "could not recover that topic creation request", err)

		return
	}
	// A committed retry uses the original approval, even if the node or
	// declaration is now unavailable. Enabled alone does not grant anything.
	if !retried && len(vaultGrants) > 0 {
		stamp, err := a.createVaultConfig(r.Context(), req)
		if err != nil {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: fmt.Sprintf("Could not check Vault grants: %v. Probe the project with cloning enabled first.", err)})
			return
		}
		// The successful composition read is the approval boundary, not the commit.
		if err := checkVaultGrants(stamp, vaultGrants); err != nil {
			a.vaultFailure(w, r, err)
			return
		}
	}
	if !retried && !a.nodeRunsSandboxes(w, r, *node) {
		return
	}
	imageTag := committed.ImageTag
	if !retried {
		var pinned bool
		if imageTag, pinned = a.topicImageTag(w, r, req.ImageTag); !pinned {
			return
		}
	}

	// A topic is named here, when it is made, from what is already in hand.
	name, source := strings.TrimSpace(req.Name), store.NameUser
	if name == "" {
		name, source = defaultName(req.Repo, req.Dir), store.NameDefault
	}

	record := store.Topic{
		MCP:             initialMCP,
		Fleet:           req.Fleet,
		ID:              store.NewID("tpc"),
		NodeID:          req.NodeID,
		CreateRequestID: req.RequestID,
		Name:            name,
		Repo:            req.Repo,
		ProjectID:       req.ProjectID,
		Dir:             strings.TrimSpace(req.Dir),
		NameSource:      source,
		Docker:          req.Docker,
		ClaudeDesktop:   req.ClaudeDesktop == nil || *req.ClaudeDesktop,
		Vault:           req.Vault,
		ImageTag:        imageTag,
		// Only recover the topic whose committed create let us skip validation.
		ExpectedCreatedTopicID: committed.ID,
	}

	// Stamped here rather than left to the store, because the 202 body echoes
	// this copy of the record.
	record.CreatedAt = store.Stamp(a.now())
	snap, err := a.Store.CreateTopicLifecycle(
		r.Context(), record, store.NewID("opn"), store.ExecutionProfile{},
	)
	if err != nil {
		if errors.Is(err, store.ErrFleetNotFound) || errors.Is(err, store.ErrFleetTopicAccess) || errors.Is(err, store.ErrFleetSelection) {
			a.fleetFailure(w, r, err)
			return
		}
		if errors.Is(err, store.ErrCreateRequestConflict) {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: err.Error()})
			return
		}
		a.fail(w, r, "could not record that topic", err)

		return
	}
	record, found, err := a.Store.FindTopic(r.Context(), snap.TopicID)
	if err != nil {
		a.fail(w, r, "could not recover that topic", err)
		return
	}
	if !found {
		a.fail(w, r, "could not recover that topic", errors.New("committed topic is missing"))
		return
	}

	w.Header().Set("Location", "/api/topics/"+url.PathEscape(record.ID)+"/lifecycle")
	auth.WriteJSON(w, http.StatusAccepted, TopicCreateAccepted{
		Topic: ProjectTopic{ProjectID: record.ProjectID, Topic: protocol.Topic{
			ID: record.ID, Name: record.Name, Repo: record.Repo, Dir: record.Dir,
			CreatedAt: started(record),
		}},
		Lifecycle: lifecycleWire(snap),
	})

	// After the answer: the commit is what the 202 promised, and delivering
	// the operation it created must neither delay that answer nor die with
	// this request's context.
	a.KickDrain(r.Context())
}

// initialTopicMCP validates all requested names before creation can resolve an
// image. Retaining the requested map separately keeps exact
// retries independent of later changes to the hub's inherited access levels.
func (a *API) initialTopicMCP(ctx context.Context, enabled bool, overrides map[string]string) (store.MCPInitialSettings, error) {
	initial := store.MCPInitialSettings{Enabled: enabled, Overrides: overrides, Differences: map[string]string{}}
	if len(overrides) == 0 {
		return initial, nil
	}
	tools, err := mcpCatalog()
	if err != nil {
		return initial, err
	}
	defaults, err := a.Store.MCPHubOverrides(ctx)
	if err != nil {
		return initial, fmt.Errorf("read initial MCP permission defaults: %w", err)
	}
	levels := make(map[string]string, len(tools))
	for _, tool := range tools {
		level := tool.DefaultLevel
		if override, ok := defaults[tool.Name]; ok {
			level = override
		}
		levels[tool.Name] = level
	}
	for tool, level := range overrides {
		baseline, known := levels[tool]
		// Caller validation: only catalog tools and explicit access levels may
		// produce initial settings, including while the integration is disabled.
		if !known || (level != "allow" && level != "approval" && level != "blocked") {
			return initial, fmt.Errorf("%w: tool %q, level %q", store.ErrInvalidMCPOverride, tool, level)
		}
		if baseline != level {
			initial.Differences[tool] = level
		}
	}
	return initial, nil
}

// renameTopic gives one a new name.
func (a *API) renameTopic(w http.ResponseWriter, r *http.Request) {
	var req RenameTopicRequest
	if !read(w, r, &req) {
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "a topic name is required"})

		return
	}

	// The operator's, so nothing may change it again.
	renamed, err := a.Store.RenameTopic(r.Context(), r.PathValue("id"), name, store.NameUser)
	if err != nil {
		a.fail(w, r, "could not rename that topic", err)

		return
	}
	if !renamed {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// ResetTopicRequest is the body of POST /api/topics/{topicId}/reset.
type ResetTopicRequest struct {
	// Mode is the reset the operator asked for: "hard" or "soft". Anything
	// else is refused here, before a node ever sees it, rather than quietly
	// treated as either.
	Mode string `json:"mode"`
	// ExpectedRevision fences the reset to the lifecycle snapshot the operator
	// acted on. A stale dialog receives the current snapshot and starts no work.
	ExpectedRevision uint64 `json:"expectedRevision"`
	// ImageTag moves the topic's combined default image pin as part of the
	// rebuild, which only a hard reset can do: a soft reset boots the disk it
	// kept, from the image that disk was already built from. Absent keeps the
	// pin — Destroy & recreate never changes the version on its own.
	ImageTag string `json:"imageTag,omitempty"`
}

// topicImageTag settles which combined default image version a create pins a
// topic to, and writes the refusal itself when it cannot. A topic that names
// none takes the current version.
func (a *API) topicImageTag(
	w http.ResponseWriter, r *http.Request, asked string,
) (string, bool) {
	asked = strings.TrimSpace(asked)
	if asked == "" {
		images, ok := a.sandboxImageVersions(w, r)
		if !ok {
			return "", false
		}

		return images.Current, true
	}

	return a.publishedImageTag(w, r, asked)
}

// publishedImageTag proves a version the operator named is one the registry
// publishes, and writes the refusal itself when it is not. A tag nobody
// published is a preparation that fails after the operator has already
// committed a topic to it, and the check is the same for a create and for a
// Destroy & recreate.
func (a *API) publishedImageTag(w http.ResponseWriter, r *http.Request, asked string) (string, bool) {
	images, ok := a.sandboxImageVersions(w, r)
	if !ok {
		return "", false
	}
	if !slices.Contains(images.Versions, asked) {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{
			Error: fmt.Sprintf("%s is not a published version of %s", asked, protocol.SandboxImageRepository),
		})

		return "", false
	}

	return asked, true
}

// sandboxImageVersions is the listing with the refusal written for the caller.
// When the registry cannot be asked at all nothing is invented: the named
// cause travels as a 409 and no topic is created or rebuilt.
func (a *API) sandboxImageVersions(
	w http.ResponseWriter, r *http.Request,
) (protocol.SandboxImages, bool) {
	images, err := a.SandboxImageVersions(r.Context())
	if err != nil {
		a.log().Warn("could not settle a topic's sandbox image version",
			"method", r.Method, "path", r.URL.Path, "error", err)
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: sandboxImagesCause(err)})

		return protocol.SandboxImages{}, false
	}

	return images, true
}

// resetTopic rebuilds a topic's VM: SBX-18's two resets, and SBX-07's retry
// for a failed preparation. The node answers accepted or refused at once, and
// completion is observed through the topic's preparation, which the dialog
// already polls.
func (a *API) resetTopic(w http.ResponseWriter, r *http.Request) {
	var req ResetTopicRequest
	if !read(w, r, &req) {
		return
	}
	if req.Mode != "hard" && req.Mode != "soft" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{
			Error: fmt.Sprintf("%q is not a reset — only \"hard\" and \"soft\" exist", req.Mode),
		})

		return
	}
	if req.Mode == "soft" && strings.TrimSpace(req.ImageTag) != "" {
		// A restart boots the retained disk, which was built from the image it
		// already holds: a version named here would change the record without
		// changing a byte of what runs.
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{
			Error: "a restart keeps the image its disk was built from — only Destroy & recreate can change the version",
		})

		return
	}
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read that topic", err)

		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})

		return
	}
	if req.Mode == "soft" {
		// Caller validation (IDL 0106): Start is how a stopped topic runs
		// again, and Unarchive then Start how an archived one does. A restart
		// would boot the VM and leave the topic filed as stopped or archived.
		view, err := a.Store.TopicView(r.Context(), topic.NodeID, topic.ID)
		if err != nil {
			a.fail(w, r, "could not read the topic's archive and stop settings", err)

			return
		}
		if view.Stopped {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{
				Error: "could not restart the topic because it is stopped — start the topic to run its sandbox again",
			})

			return
		}
		if view.Archived {
			auth.WriteJSON(w, http.StatusConflict, auth.Problem{
				Error: "could not restart the topic because it is archived — unarchive and start the topic to run its sandbox again",
			})

			return
		}
	}
	// Only when the operator named a version: an ordinary reset must not
	// depend on the registry answering.
	imageTag := strings.TrimSpace(req.ImageTag)
	if imageTag != "" {
		var published bool
		if imageTag, published = a.publishedImageTag(w, r, imageTag); !published {
			return
		}
	}

	_, connected := a.Nodes.Get(topic.NodeID)
	if !connected {
		auth.WriteJSON(w, http.StatusConflict,
			auth.Problem{Error: "that topic's node is not connected to this hub"})

		return
	}

	// The durable record turns first: the dialog and the Overview read the
	// hub's lifecycle, so a reset that only asked the node would leave them
	// watching the old state while the VM rebuilds. Intending here allocates
	// the operation the node's progress reports bind to.
	kind := lifecycle.KindRestart
	if req.Mode == "hard" {
		kind = lifecycle.KindRecreate
	}
	_, hasLifecycle, err := a.Store.Lifecycle(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read the topic's lifecycle", err)

		return
	}
	if !hasLifecycle {
		// No surviving database holds a sandboxed topic without a record —
		// they are created together since the durable lifecycle landed, and
		// the older alpha schemas were invalidated with the migration
		// renumbering — so this is a corrupted store speaking, not a legacy.
		auth.WriteJSON(w, http.StatusConflict,
			auth.Problem{Error: "that topic has no lifecycle record to reset"})

		return
	}
	// The new pin, if the operator named one, commits with the operation that
	// boots it. A recreate that named none leaves the pin alone: Destroy &
	// recreate rebuilds the environment, not the version it is held to.
	// Dispatch resolves fresh capabilities against that operation's pin;
	// Restart uses the applied profile instead.
	// A recreate unarchives an archived topic in its commit, and the archived
	// flag serializes with cloud resolve/mint/delivery the way setTopicView's
	// filing does.
	a.googleMu.Lock()
	snap, err := a.Store.IntendLifecycleWithImage(
		r.Context(), topic.ID, kind, store.NewID("opn"), req.ExpectedRevision, imageTag,
	)
	a.googleMu.Unlock()
	if err != nil {
		auth.WriteJSON(w, http.StatusConflict, struct {
			protocol.TopicLifecycle
			Error string `json:"error"`
		}{TopicLifecycle: lifecycleWire(snap), Error: refusalSentence(err, snap)})

		return
	}

	// Destroy & recreate discards the sandbox identity authorized by these leases.
	if kind == lifecycle.KindRecreate {
		a.endRelayLeases("", topic.ID, "")
	}

	// Not the request's context past this point in spirit — but the node
	// answers accepted in one round trip, so the request simply waits for it.
	ctx, cancel := context.WithTimeout(r.Context(), nodeTimeout)
	defer cancel()

	// The lifecycle command is both durable custody and execution. The node
	// persists it before answering and starts it idempotently, so a Hub crash
	// can redispatch the same operation without abandoning work already in
	// flight or starting it twice.
	delivery := a.deliverOneLifecycle(ctx, store.PendingOperation{
		TopicID: topic.ID, NodeID: topic.NodeID, OperationID: snap.Op.ID,
		Kind: kind, Generation: snap.Generation,
	})
	if delivery == lifecycleDeliveryConfigFailure {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "sandbox configuration could not be composed; the lifecycle records config_unreadable"})
		return
	}
	if delivery == lifecycleDeliveryRefused {
		a.abandonLifecycleDelivery(context.WithoutCancel(r.Context()), topic.ID, snap.Op.ID, "the node did not take custody of the reset")
		auth.WriteJSON(w, http.StatusBadGateway,
			auth.Problem{Error: "that topic's node did not take the reset"})

		return
	}
	if delivery == lifecycleDeliveryUncertain {
		w.Header().Set("Location", "/api/topics/"+url.PathEscape(topic.ID)+"/lifecycle")
		auth.WriteJSON(w, http.StatusAccepted, lifecycleWire(snap))
		return
	}

	// The node took the reset; deliverOneLifecycle closed the topic's notices.
	// 204 rather than 202: accepted-and-nothing-to-say, in the one shape the
	// app's client reads without a body.
	w.WriteHeader(http.StatusNoContent)
}

// abandonLifecycleDelivery fails an operation its node explicitly refused.
// Best-effort: an abandon that itself fails leaves the record preparing, is
// logged, and the node's next reconciliation judges the daemon-less custody.
func (a *API) abandonLifecycleDelivery(ctx context.Context, topicID, opID, message string) {
	if _, err := a.Store.AbandonLifecycleOperation(ctx, topicID, opID, lifecycle.Failure{
		Category:  "infrastructure",
		Code:      "lifecycle_not_started",
		Retryable: true,
		Message:   message,
		At:        store.Stamp(a.now()),
	}); err != nil {
		a.log().Warn("could not abandon a lifecycle operation the node refused",
			"topic", topicID, "operation", opID, "error", err)
	}
}

// refusalSentence is an intend refusal in the operator's language rather than
// the reducer's: the open operation and the state are named, the vocabulary
// is the app's.
func refusalSentence(err error, current store.LifecycleSnapshot) string {
	switch {
	case errors.Is(err, lifecycle.ErrActiveOperation):
		open := ""
		if current.Op != nil {
			open = " (" + current.Op.ID + ")"
		}
		return "that topic is already being prepared — wait for the open operation" + open + " to finish"
	case errors.Is(err, lifecycle.ErrIllegalTransition) &&
		current.State == lifecycle.StateFailed:
		return "a failed sandbox is only rebuilt by Destroy & recreate"
	case errors.Is(err, store.ErrStaleRevision):
		return "the topic changed while you were looking at it — try again"
	}

	return err.Error()
}

// TopicConfigDriftResponse separates runtime edits requiring Restart from known
// build edits requiring Recreate. Changed includes either kind and SSH drift.
// Recorded describes the runtime baseline; BuildKnown independently describes
// whether a successful build proved the immutable declaration. Old topics can
// retain a usable runtime baseline while their historical build remains unknown.
type TopicConfigDriftResponse struct {
	BuildChanged       bool    `json:"buildChanged"`
	BuildKnown         bool    `json:"buildKnown"`
	RuntimeChanged     bool    `json:"runtimeChanged"`
	ConfigError        string  `json:"configError,omitempty"`
	Recorded           bool    `json:"recorded"`
	Changed            bool    `json:"changed"`
	SSHRevision        *uint64 `json:"sshRevision,omitempty"`
	AppliedSSHRevision *uint64 `json:"appliedSSHRevision,omitempty"`
}

// topicConfigDrift compares current declarations with the last successful boot.
// Pre-feature topics without that snapshot keep the existing runtime-provenance
// comparison, without claiming knowledge of their historical build inputs.
func (a *API) topicConfigDrift(w http.ResponseWriter, r *http.Request) {
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read that topic", err)

		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})

		return
	}

	runtimeHash, _, recorded, err := a.Store.TopicProvenance(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read the topic's provenance", err)

		return
	}
	drift := TopicConfigDriftResponse{Recorded: recorded}
	applied, err := a.Store.AppliedSandboxConfig(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read applied sandbox configuration", err)
		return
	}
	state, _, err := a.Store.Lifecycle(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read topic lifecycle", err)
		return
	}
	if applied != nil && applied.ResourceGeneration == state.ResourceGeneration {
		runtimeHash, recorded, drift.Recorded = applied.Stamp.RuntimeConfigHash, true, true
		drift.BuildKnown = applied.BuildKnown
	}
	sshState, err := a.Store.TopicSSHState(r.Context(), topic.ID)
	if err != nil && !errors.Is(err, store.ErrSSHStateMissing) {
		a.fail(w, r, "could not read the topic's SSH application", err)
		return
	}
	// A topic without recorded application has no SSH drift fact to compare.
	if sshState.Applied != nil {
		current, err := a.Store.SSHSettings(r.Context())
		if err != nil {
			a.fail(w, r, "could not read SSH settings", err)
			return
		}
		applied := sshState.Applied.Snapshot.Revision
		drift.SSHRevision, drift.AppliedSSHRevision = &current.Revision, &applied
		drift.Recorded, drift.Changed = true, current.Revision != applied
		drift.RuntimeChanged = drift.Changed
	}
	if !recorded {
		// A built VM with no runtime baseline needs preparation before drift
		// can clear. A pending preparation has no build to compare yet.
		lifecycleState, exists, err := a.Store.Lifecycle(r.Context(), topic.ID)
		if err != nil {
			a.fail(w, r, "could not read the topic's lifecycle", err)
			return
		}
		if exists && (lifecycleState.State == lifecycle.StateReady || lifecycleState.State == lifecycle.StateStopped) {
			drift.Changed = true
		}
		auth.WriteJSON(w, http.StatusOK, drift)

		return
	}

	node, connected := a.Nodes.Get(topic.NodeID)
	if !connected {
		auth.WriteJSON(w, http.StatusConflict,
			auth.Problem{Error: "that topic's node is not connected to this hub"})

		return
	}

	current, _, err := a.effectiveConfigOnNode(r.Context(), topic, node)
	if err != nil {
		drift.Changed, drift.ConfigError = true, err.Error()
		auth.WriteJSON(w, http.StatusOK, drift)
		return
	}
	if applied != nil && applied.ResourceGeneration == state.ResourceGeneration {
		if drift.BuildKnown {
			same, err := sandbox.SameBuildDeclaration(applied.Stamp, current)
			if err != nil {
				drift.ConfigError = err.Error()
				drift.Changed = true
				auth.WriteJSON(w, http.StatusOK, drift)
				return
			}
			drift.BuildChanged = !same
		}
		candidate, _, err := a.composeConfigOnNode(r.Context(), topic, node, true)
		if err != nil {
			drift.ConfigError = err.Error()
			drift.Changed = true
			auth.WriteJSON(w, http.StatusOK, drift)
			return
		}
		drift.RuntimeChanged = candidate.RuntimeConfigHash != runtimeHash
	} else {
		drift.RuntimeChanged = current.RuntimeConfigHash != runtimeHash
	}
	drift.RuntimeChanged = drift.RuntimeChanged || drift.Changed
	drift.Changed = drift.RuntimeChanged || drift.BuildChanged
	auth.WriteJSON(w, http.StatusOK, drift)
}

// deleteTopic forgets the work here and then ends it there.
//
// In that order, and the deletion does not depend on the machine agreeing. An
// operator who deletes a topic has decided it is over; a hub that made that
// conditional on a laptop being awake would leave a row nobody can remove — not
// now, and not tomorrow either, because the laptop is in a bag or in a bin. The
// hub owns topics, so this is the hub's to answer.
//
// A machine that is connected is asked while the operator waits, which costs up
// to endTimeout: the common case is a machine that is right there, and telling
// them it is done the moment it is done is worth the wait. What does not happen
// is failing.
//
// What the node has to do — remove the topic's sandbox, terminals and other
// resources — becomes an errand. Tried now if the machine is
// listening, retried while anybody is looking, and given up on after
// ForgetPatience. The topic is deleted however that turns out — the errand is
// about the machine catching up, not about whether the deletion happened.
func (a *API) deleteTopic(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	topic, found, err := a.Store.FindTopic(r.Context(), id)
	if err != nil {
		a.fail(w, r, "could not read that topic", err)

		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})

		return
	}

	gate := a.gate(topic.NodeID)
	gate.mu.Lock()
	deleted, err := a.Store.ForgetTopic(r.Context(), id, topic.NodeID)
	gate.mu.Unlock()
	if err != nil {
		a.fail(w, r, "could not forget that topic", err)

		return
	}
	if !deleted {
		// Somebody else deleted it between the two statements — two tabs, or a
		// double click. Theirs recorded the errand, and theirs owns it.
		w.WriteHeader(http.StatusNoContent)

		return
	}
	a.silenceMu.Lock()
	delete(a.silence, id)
	a.silenceMu.Unlock()
	a.endRelayLeases("", id, "")

	// Best effort, and its failure is not the operator's problem: the errand is
	// recorded, and the drain will come back to it. Claimed first, like every
	// other run of one — nothing else is holding this errand yet, but taking it
	// is what stops an overview arriving mid-request from asking the machine the
	// same thing at the same time.
	//
	// Not on the request's context. A tab closed inside endTimeout would
	// cancel the call to the machine, and the failure would be written down as
	// what the machine said — the operator would be shown "context canceled"
	// as this node's trouble, and the attempt would count against it.
	asking := context.WithoutCancel(r.Context())

	if node, connected := a.Nodes.Get(topic.NodeID); connected {
		// A drain that was already running can have taken this one and finished
		// it while the two statements above ran, which is the ordinary race and
		// not a problem: there is nothing left to read because there is nothing
		// left to do.
		errand, err := a.Store.Forget(asking, id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			a.log().Warn("could not read the errand that was just recorded",
				"topic", id, "error", err)
		case a.claim(asking, errand):
			a.settle(asking, node, errand)
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// ForgetPatience is how long a machine has to hear that a topic was deleted
// before the hub stops trying to tell it.
//
// A week, because the case this whole backlog exists for is a laptop somebody
// did not open today. Measured in time rather than in attempts: the drain runs
// whenever anybody looks at the hub, so a dozen tries is half a minute of a
// machine restarting, and writing it off for that would be writing it off for
// being briefly unwell.
const ForgetPatience = 7 * 24 * time.Hour

// endTimeout bounds one cleanup attempt of a deleted topic on its node.
const endTimeout = 20 * time.Second

// ForgetRetry is how long to leave a machine alone between attempts. The
// operator's app polls every couple of seconds; a deletion does not need to be
// asked about at that pace.
const ForgetRetry = 30 * time.Second

// acknowledgeEnding takes down the line about work this hub gave up on ending.
//
// The operator saying they have seen it, which is the only thing left to do
// about it: the topics are deleted, the machine was never told, and the hub has
// stopped asking. Nothing about the deletion changes — that happened when they
// asked for it.
func (a *API) acknowledgeEnding(w http.ResponseWriter, r *http.Request) {
	if _, err := a.Store.AcknowledgeForgets(r.Context(), r.PathValue("nodeId")); err != nil {
		a.fail(w, r, "could not acknowledge pending topic deletions", err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// drain works the backlog of deleted topics whose machines have not been told.
//
// Called from the overview, which is what the app polls: a node that comes back
// is asked again within a poll of anybody looking at it, and a hub nobody is
// looking at has nothing to keep tidy.
//
// One drain at a time. The overview is polled by every open tab, and asking a
// node to forget the same topic four times over is four ways to log the same
// failure.
func (a *API) drain(ctx context.Context, halt <-chan struct{}) {
	if !a.draining.CompareAndSwap(false, true) {
		// The running pass reruns for this; see KickDrain.
		a.drainAgain.Store(true)

		return
	}
	defer func() {
		a.draining.Store(false)
		// After the flag is down, so a kick that raced the check finds either
		// the rerun below or a free slot of its own — never a closed door.
		if a.drainAgain.CompareAndSwap(true, false) {
			a.KickDrain(ctx)
		}
	}()

	now := a.now()

	pending, err := a.Store.PendingForgets(ctx, now.Add(-ForgetRetry))
	if err != nil {
		a.log().Warn("could not read the deletion backlog", "error", err)

		return
	}

	for _, errand := range pending {
		select {
		case <-halt:
			return
		case <-ctx.Done():
			return
		default:
		}

		node, connected := a.Nodes.Get(errand.NodeID)
		if !connected {
			// Not a refusal, and not an attempt: nothing was tried, so nothing
			// is stamped and the errand is due the moment the machine is back.
			// Time still passes, though, and a laptop that is shut, lost or in
			// a bin is a machine that is never connected — so this is where the
			// patience has to run out, not only where a machine says no.
			a.giveUp(ctx, errand)

			continue
		}

		if !a.claim(ctx, errand) {
			continue
		}
		a.settle(ctx, node, errand)
	}

	a.deliverLifecycle(ctx, halt)
}

// claim takes an errand for this caller, and says whether it got it.
//
// The deletion runs one on its way out and the drain runs the rest, so the
// single-flight inside the drain was never enough: two callers could hold the
// same errand and ask the same machine at the same moment, which double-counted
// its refusals and made the operator's copy of the trouble a race.
func (a *API) claim(ctx context.Context, errand store.Forget) bool {
	now := a.now()

	claimed, err := a.Store.ClaimForget(ctx, errand.TopicID, now, now.Add(-ForgetRetry))
	if err != nil {
		a.log().Warn("could not claim a deletion", "topic", errand.TopicID, "error", err)

		return false
	}

	return claimed
}

// settle asks a connected node to end a deleted topic's work and writes down
// how it went.
//
// The machine is the caller's to find, because whether it is there decides
// something before this: an errand nobody could deliver is not an attempt, and
// stamping one would leave a machine that has just come back waiting out a
// pace set for machines that refuse.
func (a *API) settle(ctx context.Context, node nodes.Connected, errand store.Forget) {
	// The bookkeeping is not on the caller's context. A drain that runs out of
	// time mid-request would otherwise fail to write down that it tried, and
	// the errand would be due again on the very next poll — no pace at all, for
	// exactly the slow machine that caused the timeout.
	writing := context.WithoutCancel(ctx)

	ack, err := a.forgetOnNode(ctx, node, errand)
	if err != nil {
		failed, recording := a.Store.FailCleanup(writing, errand.TopicID, err.Error(), ack, a.now())
		if recording != nil {
			// Including the errand having been finished by somebody else while
			// this attempt was in flight, which is a failure about work that is
			// already ended: there is no row left to fail at.
			a.log().Warn("could not record a failed deletion",
				"topic", errand.TopicID, "error", recording)

			return
		}

		a.log().Warn("a node did not finish a deleted topic's cleanup",
			"node", errand.NodeID, "topic", errand.TopicID,
			"attempts", failed.Attempts, "error", err)

		a.giveUp(writing, failed)

		return
	}

	if err := a.Store.SettleForget(writing, errand.TopicID); err != nil {
		a.log().Warn("a topic's cleanup finished but the backlog still has it",
			"topic", errand.TopicID, "error", err)
	}
}

// giveUp stops the hub asking, if the deletion has been waiting long enough.
func (a *API) giveUp(ctx context.Context, errand store.Forget) {
	if !a.spent(errand) {
		return
	}

	if err := a.Store.AbandonForget(ctx, errand.TopicID); err != nil {
		a.log().Warn("could not give up on a deletion",
			"topic", errand.TopicID, "error", err)

		return
	}

	// Loud, because this is the end of it: the topic stays deleted and the
	// machine may still be running the work. The operator is told the same
	// thing on the page.
	a.log().Error("gave up telling a node to end a deleted topic's work",
		"node", errand.NodeID, "topic", errand.TopicID,
		"attempts", errand.Attempts, "since", errand.CreatedAt)
}

// spent reports whether a deletion has been waiting longer than any machine
// should need. A stamp that cannot be read is not a reason to give up.
func (a *API) spent(errand store.Forget) bool {
	since, err := time.Parse(time.RFC3339Nano, errand.CreatedAt)
	if err != nil {
		return false
	}

	return a.now().Sub(since) > ForgetPatience
}

// forgetOnNode executes one durable deletion errand: generation-fenced
// aggregate cleanup of the topic's sandbox, including Fleet signing custody.
//
// One attempt has endTimeout rather than nodeTimeout: the node ends each of
// the topic's process trees in turn, and
// reading the process table alone may take longer than nodeTimeout. An attempt
// abandoned sooner is recorded as failed and retried only after ForgetRetry,
// while the node keeps ending the processes it already captured.
func (a *API) forgetOnNode(
	ctx context.Context, node nodes.Connected, errand store.Forget,
) (*protocol.CleanupAck, error) {
	gate := a.gate(errand.NodeID)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, endTimeout)
	defer cancel()
	return a.cleanupTopicOnNode(ctx, node, errand)
}

// cleanupTopicOnNode sends one cleanup attempt within the caller's deadline.
func (a *API) cleanupTopicOnNode(ctx context.Context, node nodes.Connected, errand store.Forget) (*protocol.CleanupAck, error) {
	command := protocol.CleanupCommand{
		TopicID: errand.TopicID, OperationID: errand.OperationID,
		Generation: errand.Generation, Resources: errand.Manifest,
	}
	var ack protocol.CleanupAck
	if err := a.sendJSON(ctx, node, http.MethodPost, "/topic-cleanup", command, &ack); err != nil {
		return nil, fmt.Errorf("clean up topic %s: %w", errand.TopicID, err)
	}
	if ack.TopicID != command.TopicID || ack.OperationID != command.OperationID ||
		ack.Generation != command.Generation {
		return nil, errors.New("the node acknowledged a different cleanup operation")
	}
	trusted, err := protocol.ValidateCleanupAck(ack, command.Resources)
	if err != nil {
		err = fmt.Errorf("clean up topic %s: %w", errand.TopicID, err)
		if trusted {
			return &ack, err
		}
		return nil, err
	}
	if inputs := errand.GoldenContext; inputs != nil {
		claimed, err := a.Store.ClaimForgottenGoldenCheck(ctx, errand.TopicID, errand.OperationID)
		if err != nil {
			a.log().Warn("could not claim deleted topic Docker cache check", "topic", errand.TopicID, "error", err)
		}
		if claimed {
			a.dispatchGoldenCheck(ctx, node, inputs.ProjectID, inputs.Dir, "check", inputs.Image)
		}
	}
	return &ack, nil
}

// started is when a topic began, as a time rather than the string the database
// keeps. An unparseable stamp is no time at all, which is what the browser
// renders as unknown rather than as 1970.
func started(topic store.Topic) time.Time {
	at, err := time.Parse(time.RFC3339Nano, topic.CreatedAt)
	if err != nil {
		return time.Time{}
	}

	return at
}

// TopicDenialView is one denied destination as the operator sees it, read
// from the hub's durable aggregate.
type TopicDenialView struct {
	SilenceMatches []store.NetworkSilenceMatch `json:"silenceMatches,omitempty"`
	SilenceRule    string                      `json:"silenceRule,omitempty"`
	BatchAllow     string                      `json:"batchAllow,omitempty"`
	Direction      string                      `json:"direction"`
	Protocol       string                      `json:"protocol"`
	PeerKind       string                      `json:"peerKind"`
	Peer           string                      `json:"peer"`
	Port           string                      `json:"port"`
	Hostname       string                      `json:"hostname"`
	Count          int                         `json:"count"`
	FirstSeen      time.Time                   `json:"firstSeen"`
	LastSeen       time.Time                   `json:"lastSeen"`
	State          string                      `json:"state"`
	Allow          string                      `json:"allow,omitempty"`
	Reason         string                      `json:"reason,omitempty"`
	// Known names the known-domain groups the destination belongs to.
	Known []string `json:"known,omitempty"`
}

// TopicDenialsResponse is the answer to GET /api/topics/{topicId}/denials.
// Denials is never null on the wire: a topic nothing was ever denied for
// answers an empty list.
type TopicDenialsResponse struct {
	Denials           []TopicDenialView      `json:"denials"`
	Saturation        *TopicDenialSaturation `json:"saturation,omitempty"`
	PolicyAvailable   bool                   `json:"policyAvailable"`
	ChangesPending    bool                   `json:"changesPending"`
	CurrentGeneration int64                  `json:"currentGeneration,omitempty"`
	AppliedGeneration int64                  `json:"appliedGeneration,omitempty"`
}

// TopicDenialSaturation says the runtime's destination list is incomplete.
type TopicDenialSaturation struct {
	Count    int       `json:"count"`
	LastSeen time.Time `json:"lastSeen"`
}

// topicDenials answers a topic's stored denied destinations — the durable
// record the network panel renders, freshest first — and classifies them
// against the node's current policy and the hub's last applied snapshot.
// History remains visible while the node is away, but its policy state is then
// explicitly unavailable rather than inferred.
func (a *API) topicDenials(w http.ResponseWriter, r *http.Request) {
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read that topic", err)

		return
	}
	if !found {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic"})

		return
	}
	applied, hasApplied, err := a.Store.TopicNetworkApplied(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read the topic's applied network policy", err)
		return
	}
	var current hubPolicy
	policyAvailable := false
	stamp, _, configErr := a.effectiveConfig(r.Context(), topic)
	if configErr == nil {
		cfg, decodeErr := sandbox.Decode(stamp.YAML)
		if decodeErr != nil {
			a.fail(w, r, "could not read effective policy", decodeErr)
			return
		}
		current = hubPolicy{Generation: stamp.HubGeneration, Allow: cfg.Network.Allow}
		policyAvailable = hasApplied
	}

	stored, err := a.Store.TopicDenials(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read the topic's denials", err)

		return
	}
	saturated, hasSaturation, err := a.Store.TopicDenialSaturation(
		r.Context(), r.PathValue("topicId"),
	)
	if err != nil {
		a.fail(w, r, "could not read the topic's denial saturation", err)
		return
	}
	denials := make([]TopicDenialView, 0, len(stored))
	changesPending := policyAvailable && current.Generation != applied.Generation
	desiredFleet, err := a.Store.TopicFleetNetworkAllow(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read desired Fleet network policy", err)
		return
	}
	// Null is unproven boot policy, not an empty grant set. Compare exact
	// Fleet sets for removals too; unrelated vault/project rules stay intact.
	fleetApplied := slices.Clone(applied.FleetAllow)
	slices.Sort(fleetApplied)
	fleetApplied = slices.Compact(fleetApplied)
	current.FleetAllow = desiredFleet
	changesPending = changesPending || applied.FleetAllow == nil || !slices.Equal(desiredFleet, fleetApplied)
	state, hasLifecycle, err := a.Store.Lifecycle(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read Fleet network environment", err)
		return
	}
	// A recreated environment needs its own report, even with identical rules.
	changesPending = changesPending || hasLifecycle && state.Generation != applied.EnvironmentGeneration
	// The Claude Desktop switch is applied at boot like the rest of the policy.
	// The node adds its hosts, so they are never in the composed allowlist.
	claudeDesktopPending, err := a.Store.ClaudeDesktopRestartPending(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read the topic's Claude Desktop switch", err)
		return
	}
	changesPending = changesPending || claudeDesktopPending
	if current.ClaudeDesktop, err = a.Store.TopicClaudeDesktop(r.Context(), topic.ID); err != nil {
		a.fail(w, r, "could not read the topic's Claude Desktop switch", err)
		return
	}
	bootedSwitch, err := a.Store.AppliedSandboxConfig(r.Context(), topic.ID)
	if err != nil {
		a.fail(w, r, "could not read the topic's applied sandbox configuration", err)
		return
	}
	current.ClaudeDesktopBooted = bootedSwitch != nil && bootedSwitch.ClaudeDesktop
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		a.fail(w, r, "could not read the service catalog", err)
		return
	}
	if current.ClaudeDesktopHosts, err = catalog.ClaudeDesktopHosts(); err != nil {
		a.fail(w, r, "could not read the Claude Desktop hosts", err)
		return
	}
	silence, err := a.networkSilenceRules(r.Context(), topic.ProjectID)
	if err != nil {
		a.fail(w, r, "could not read silence rules", err)
		return
	}
	classifier, err := silence.Classifier()
	if err != nil {
		a.fail(w, r, "could not classify silence rules", err)
		return
	}
	for _, denial := range stored {
		view := TopicDenialView{
			Direction: denial.Direction, Protocol: denial.Protocol, PeerKind: denial.PeerKind,
			Peer: denial.Peer, Port: denial.Port, Hostname: denial.Hostname, Count: denial.Count,
			FirstSeen: denial.FirstSeen, LastSeen: denial.LastSeen,
		}
		classifyDenial(&view, denial, current, applied, policyAvailable, hasApplied)
		if view.State == "pending-restart" {
			changesPending = true
		}
		view.SilenceMatches = classifier.Matches(topic.ID, denial.DenialDestination)
		exact, _ := denialAllowRule(denial.DenialDestination)
		view.SilenceRule = suggestedSilenceRule(exact)
		if view.Allow != "" && len(view.SilenceMatches) == 0 {
			view.BatchAllow = safeBatchRule(exact, view.Known, classifier)
		}
		denials = append(denials, view)
	}
	response := TopicDenialsResponse{
		Denials: denials, PolicyAvailable: policyAvailable,
		CurrentGeneration: current.Generation, AppliedGeneration: applied.Generation,
		ChangesPending: changesPending,
	}
	if hasSaturation {
		response.Saturation = &TopicDenialSaturation{
			Count: saturated.Count, LastSeen: saturated.LastSeen,
		}
	}
	auth.WriteJSON(w, http.StatusOK, response)
}

// claudeDesktopReason says why a denied Claude Desktop host gets no allow rule.
const claudeDesktopReason = "Opened per topic by the Claude Desktop switch."

type hubPolicy struct {
	Generation int64
	Allow      []string
	FleetAllow []string
	// ClaudeDesktopHosts are the hosts the node opens for the topic's Claude
	// Desktop switch; ClaudeDesktop is the switch now, ClaudeDesktopBooted
	// the switch the last successful boot applied.
	ClaudeDesktopHosts  []string
	ClaudeDesktop       bool
	ClaudeDesktopBooted bool
}

func classifyDenial(
	view *TopicDenialView,
	denial store.TopicDenial,
	current hubPolicy,
	applied store.TopicNetworkApplied,
	policyAvailable, hasApplied bool,
) {
	rule, reason := denialAllowRule(denial.DenialDestination)
	allow, known := knownAllowRule(rule)
	view.Known = known
	if !policyAvailable {
		view.State = "unavailable"
		view.Reason = "Current Sandbox policy is unavailable, so this destination cannot be classified or changed."
		return
	}
	// Fleet authorizes exact TCP endpoints, including IP literals; do not route
	// its evidence through vault's hostname-only actionable-rule validator.
	fleetRule := ""
	if denial.Direction == "egress" && denial.Protocol == "tcp" && (denial.PeerKind == "domain" || denial.PeerKind == "address") && denial.Port != "" {
		fleetRule = net.JoinHostPort(denial.Peer, denial.Port)
	}
	if fleetRule != "" && fleetNetworkRuleCovers(applied.FleetAllow, fleetRule) {
		if denial.LastSeen.After(applied.FleetAppliedAt) {
			view.State = "denied-again"
		} else {
			view.State = "rule-active"
		}
		return
	}
	if fleetRule != "" && fleetNetworkRuleCovers(current.FleetAllow, fleetRule) {
		view.State = "pending-restart"
		return
	}
	if hasApplied && coversNetworkRule(applied.Allow, rule) {
		if denial.LastSeen.After(applied.AppliedAt) {
			view.State = "denied-again"
		} else {
			view.State = "rule-active"
		}
		return
	}
	if coversNetworkRule(current.Allow, rule) {
		view.State = "pending-restart"
		return
	}
	// The topic's Claude Desktop switch governs its hosts: no project-wide
	// rule is offered for them, so the switch stays the one control.
	if coversNetworkRule(current.ClaudeDesktopHosts, rule) {
		switch {
		case !current.ClaudeDesktop:
			view.State = "claude-desktop-off"
		case !current.ClaudeDesktopBooted:
			view.State = "pending-restart"
		case denial.LastSeen.After(applied.AppliedAt):
			view.State = "denied-again"
		default:
			view.State = "rule-active"
		}
		return
	}
	view.State = "denied"
	view.Reason = reason
	if reason == "" {
		view.Allow = allow
	}
}

func fleetNetworkRuleCovers(rules []string, target string) bool {
	host, port, err := net.SplitHostPort(target)
	// Caller validation: incomplete runtime evidence cannot assert an exact rule.
	if err != nil {
		return false
	}
	address, addressErr := netip.ParseAddr(host)
	for _, rule := range rules {
		candidate, candidatePort, err := net.SplitHostPort(rule)
		// Malformed rules or a different TCP port cannot cover the observed peer.
		if err != nil || port != candidatePort {
			continue
		}
		if addressErr == nil {
			candidateAddress, err := netip.ParseAddr(candidate)
			if err == nil && candidateAddress == address {
				return true
			}
		} else if strings.EqualFold(host, candidate) {
			return true
		}
	}
	return false
}

// denialAllowRule is the host rule that would let one denied destination
// through, or the reason there is none. It reads the destination alone, so a
// single topic's denial and a whole project's summed one get the same answer.
func denialAllowRule(dest store.DenialDestination) (string, string) {
	return dest.NetworkRule()
}

// knownAllowRule is the rule to offer for an exact host rule, and the
// known-domain groups its host belongs to. A host the catalogue covers with a
// wildcard is offered the wildcard's leading-dot suffix, port kept, so one rule
// opens the ecosystem rather than one name in it.
func knownAllowRule(rule string) (string, []string) {
	host, port := vault.SplitDestination(rule)
	match, ok := knowndomains.Default().Lookup(host)
	if !ok {
		return rule, nil
	}
	if port == "" {
		return match.Rule, match.Groups
	}
	return match.Rule + ":" + port, match.Groups
}

// coversNetworkRule reports whether any of rules lets the exact host rule
// through: the same host and port, or a leading-dot suffix naming the host's
// domain — the reading the node's firewall gives the same entry.
func coversNetworkRule(rules []string, exact string) bool {
	for _, rule := range rules {
		if vault.NetworkRuleCovers(rule, exact) {
			return true
		}
	}
	return false
}
