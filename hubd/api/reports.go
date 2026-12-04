package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// Reports is the narrow node-facing control API served only on streams a node
// opens over its own tunnel. The reporting context is the caller identity.
func (a *API) Reports() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /mcp/tools", a.listMCPTools)
	mux.HandleFunc("POST /mcp/calls", a.callMCPTool)
	mux.HandleFunc("POST /fleet-agent/open", a.fleetOpen)
	mux.HandleFunc("POST /fleet-agent/config", a.fleetConfig)
	mux.HandleFunc("POST /fleet-agent/bind", a.fleetBind)
	mux.HandleFunc("POST /fleet-agent/identities", a.fleetIdentities)
	mux.HandleFunc("POST /fleet-agent/sign", a.fleetSign)
	mux.HandleFunc("POST /fleet-agent/close", a.fleetClose)
	mux.HandleFunc("POST /browser-requests", a.recordBrowserRequest)
	mux.HandleFunc("POST /topic-denials", a.recordDenials)
	mux.HandleFunc("POST /notices", a.recordNotice)
	mux.HandleFunc("POST /topic-provenance", a.recordProvenance)
	mux.HandleFunc("POST /topic-network-applied", a.recordNetworkApplied)
	mux.HandleFunc("POST /topic-lifecycle-reports", a.recordLifecycleReport)
	mux.HandleFunc("POST /project-docker-cache-reports", a.recordDockerCacheReport)
	mux.HandleFunc("POST /reports/sandbox-storage", a.recordSandboxStorage)
	mux.HandleFunc("POST /topic-lifecycle-idle-stops", a.recordLifecycleIdleStop)
	mux.HandleFunc("POST /surviving-topics", a.survivingTopics)
	mux.HandleFunc("GET /clone-credential", a.cloneCredential)
	mux.HandleFunc("POST /ssh-agent/context", a.sshContext)
	mux.HandleFunc("POST /ssh-agent/applied", a.applySSH)
	mux.HandleFunc("POST /ssh-agent/identities", a.sshIdentities)
	mux.HandleFunc("POST /ssh-agent/sign", a.signSSH)
	mux.HandleFunc("GET /registry-credential", a.registryCredential)
	mux.HandleFunc("GET /vault-profiles", a.nodeVaultProfiles)
	mux.HandleFunc("POST /vault-token", a.nodeVaultToken)
	mux.HandleFunc("POST /secret-token", a.nodeSecretToken)
	mux.HandleFunc("POST /registry-token", a.nodeRegistryToken)
	mux.HandleFunc("POST /golden-registry-token", a.nodeGoldenRegistryToken)
	mux.HandleFunc("POST /vault-network-applied", a.nodeVaultNetworkApplied)
	mux.HandleFunc("POST /vault-terraform", a.nodeVaultTerraform)
	mux.HandleFunc("GET /sandbox-diagnostics", a.sandboxDiagnostics)
	return a.fleetWakeAfter(mux)
}

func (a *API) sandboxDiagnostics(w http.ResponseWriter, r *http.Request) {
	if _, overTunnel := nodes.Reporting(r.Context()); !overTunnel {
		auth.WriteJSON(w, http.StatusForbidden,
			auth.Problem{Error: "sandbox diagnostics are fetched over a node's own tunnel"})

		return
	}
	level, err := a.Store.SandboxLogLevel(r.Context())
	if err != nil {
		a.log().Error("reading the sandbox log level for a node", "error", err)
		auth.WriteJSON(w, http.StatusInternalServerError,
			auth.Problem{Error: "could not read the sandbox log level"})

		return
	}
	instrumentation, err := a.Store.SandboxInstrumentation(r.Context())
	if err != nil {
		a.log().Error("reading sandbox instrumentation for a node", "error", err)
		auth.WriteJSON(w, http.StatusInternalServerError,
			auth.Problem{Error: "could not read sandbox instrumentation"})

		return
	}
	auth.WriteJSON(w, http.StatusOK, protocol.SandboxDiagnostics{LogLevel: level, Instrumentation: instrumentation})
}

// registryCredentialResponse is what the hub answers a node asking how to pull a
// sandboxed topic's release-selected default image. Token is empty when the hub
// holds no DHI registry credential: the node fails preparation loudly rather
// than pulling unauthenticated, which the strict default-image contract forbids.
//
// Like cloneCredentialResponse this lives here and not in protocol: it carries a
// secret, it is spoken only over a node's own tunnel, and nothing the browser
// holds ever sees it.
type registryCredentialResponse struct {
	Username  string     `json:"username"`
	Token     string     `json:"token"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// registryCredential supplies exact-host credentials for default images, explicit
// project images and Dockerfile builds. An approved cloud mapping takes precedence
// over static credentials and never falls back to them on failure. Cloud issuance
// requires the topic's exact active preparation operation, checked again after
// Google returns the token. A configured but unapproved cloud mapping is denied.
// Otherwise the handler returns the operator's encrypted-at-rest static pair for
// that host, or an empty response when none is stored.
//
// Like every handler on this surface it answers only on a node's own tunnel, and
// only about a topic that node runs: the topic's node id has to be the one the
// tunnel carried. The token is never logged.
func (a *API) registryCredential(w http.ResponseWriter, r *http.Request) {
	nodeID, overTunnel := nodes.Reporting(r.Context())
	if !overTunnel {
		auth.WriteJSON(w, http.StatusForbidden,
			auth.Problem{Error: "a registry credential is fetched over a node's own tunnel"})

		return
	}

	topic := r.URL.Query().Get("topic")
	if topic == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a registry credential names the topic it is for"})

		return
	}

	found, ok, err := a.Store.FindTopic(r.Context(), topic)
	if err != nil {
		a.log().Error("reading a topic for its registry credential", "topic", topic, "error", err)
		auth.WriteJSON(w, http.StatusInternalServerError,
			auth.Problem{Error: "could not read the topic"})

		return
	}
	if !ok || found.NodeID != nodeID {
		// A topic this node does not run is answered the same as one that does not
		// exist, so a probe learns nothing — not even whether a credential exists.
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "no such topic on this node"})

		return
	}

	// The node names the exact registry host its pull is about, and gets that
	// host's credential or nothing — no suffix, subdomain or fallback. An
	// empty token is the honest answer when there is no stored credential:
	// the node turns it into a named, fail-fast preparation error.
	host := r.URL.Query().Get("host")
	if host == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a registry credential is asked for by exact host"})

		return
	}
	a.googleMu.Lock()
	defer a.googleMu.Unlock()
	status, err := a.Store.TopicVault(r.Context(), topic)
	if err != nil {
		a.vaultFailure(w, r, err)
		return
	}
	canonical, canonicalErr := vault.ExactGrantHost(host)
	for _, candidate := range status.Grants {
		// Both sides collapse Docker Hub's names: the asked-for host through
		// ExactGrantHost, the approved host as the operator's row spells it.
		if canonicalErr != nil || candidate.Kind != vault.BuildGrant || candidate.Retired ||
			vault.CanonicalRegistryHost(candidate.Host) != canonical {
			continue
		}
		grant, err := a.Store.ResolveBuildVaultGrant(r.Context(), nodeID, topic, host)
		if err != nil {
			a.vaultFailure(w, r, err)
			return
		}
		current, present, err := a.Store.Lifecycle(r.Context(), topic)
		if err != nil {
			a.fail(w, r, "could not read build authorization", err)
			return
		}
		if !present || current.Op == nil || current.Op.ID != r.URL.Query().Get("operationId") ||
			(current.Op.Status != lifecycle.StatusAccepted && current.Op.Status != lifecycle.StatusRunning) {
			// The node may fetch this credential only for the exact active preparation it is executing.
			auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "Cloud build credentials require the current preparation operation"})
			return
		}
		token, err := a.mintVaultCredential(r.Context(), grant, time.Hour)
		if err != nil {
			a.googleFailure(w, r, err)
			return
		}
		if err := a.Store.FinalizeVaultBuildIssuance(r.Context(), nodeID, topic, r.URL.Query().Get("operationId"), grant.ID, token.ExpiresAt); err != nil {
			a.vaultFailure(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		auth.WriteJSON(w, http.StatusOK, registryCredentialResponse{Username: "oauth2accesstoken", Token: token.AccessToken, ExpiresAt: &token.ExpiresAt})
		return
	}
	if r.URL.Query().Get("requireVault") == "true" {
		// A configured cloud mapping without approval must never receive a static credential instead.
		auth.WriteJSON(w, http.StatusForbidden, auth.Problem{Error: "Approve the configured cloud registry integration in the hub"})
		return
	}
	// A static pair is stored under docker.io, and a pull may ask for Docker
	// Hub under any of its names.
	username, token, present, err := a.Store.RegistryCredential(r.Context(), vault.CanonicalRegistryHost(host))
	if err != nil {
		a.log().Error("reading a registry credential for a topic",
			"topic", topic, "host", host, "error", err)
		auth.WriteJSON(w, http.StatusInternalServerError,
			auth.Problem{Error: "could not read the credential"})

		return
	}
	if !present {
		auth.WriteJSON(w, http.StatusOK, registryCredentialResponse{})

		return
	}

	auth.WriteJSON(w, http.StatusOK, registryCredentialResponse{Username: username, Token: token})
}

// cloneCredentialResponse is what the hub answers a node asking how to clone a
// sandboxed topic's repository. Token is empty when the hub has no valid
// credential for the repo: the node fails preparation loudly rather than
// cloning anonymously, naming Repo so the operator knows which one to add.
//
// This type lives here and not in protocol: it carries a secret, it is spoken
// only over a node's own tunnel, and nothing the browser holds ever sees it —
// so it is deliberately kept out of the app-facing contract.
type cloneCredentialResponse struct {
	Project protocol.ProjectDescriptor `json:"project"`
	Source  *protocol.RepositorySource `json:"source"`
	Repo    string                     `json:"repo"`
	Token   string                     `json:"token"`
}

// cloneCredential hands the node the token to clone a sandboxed topic's repo
// with. It is the hub→node half of the per-repo PAT: the operator stores the
// token under Projects, the hub keeps it encrypted at rest, and this is where it
// crosses to the one node that runs the topic — never onto the VM's disk, which
// is the node's contract with the credential from here on.
//
// Like every handler on this surface it answers only on a node's own tunnel, and
// it will only tell a node about a topic that node runs: the topic's node id has
// to be the one the tunnel carried. A node cannot ask after another node's repo.
func (a *API) cloneCredential(w http.ResponseWriter, r *http.Request) {
	nodeID, overTunnel := nodes.Reporting(r.Context())
	if !overTunnel {
		auth.WriteJSON(w, http.StatusForbidden,
			auth.Problem{Error: "a clone credential is fetched over a node's own tunnel"})

		return
	}

	topic := r.URL.Query().Get("topic")
	if topic == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a clone credential names the topic it is for"})

		return
	}

	found, ok, err := a.Store.FindTopic(r.Context(), topic)
	if err != nil {
		a.log().Error("reading a topic for its clone credential", "topic", topic, "error", err)
		auth.WriteJSON(w, http.StatusInternalServerError,
			auth.Problem{Error: "could not read the topic"})

		return
	}
	if !ok || found.NodeID != nodeID {
		// A topic this node does not run is a topic this node is not told about,
		// answered the same as one that does not exist so a probe learns nothing.
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "no such topic on this node"})

		return
	}

	// An empty token is the honest answer when there is no valid credential: the
	// repo is named so the node's failure can name it too. A repo the operator
	// never configured, and one whose token GitHub rejected, arrive here alike.
	token := ""
	if found.Repo != "" {
		stored, present, err := a.Store.ProjectCredentialToken(r.Context(), found.ProjectID)
		if err != nil {
			a.log().Error("reading a repo's clone token", "repo", found.Repo, "error", err)
			auth.WriteJSON(w, http.StatusInternalServerError,
				auth.Problem{Error: "could not read the credential"})

			return
		}
		if present {
			token = stored
		}
	}

	project, err := a.projectDescriptor(r.Context(), found.ProjectID)
	if err != nil {
		a.fail(w, r, "could not read clone project identity", err)
		return
	}
	source, err := a.Store.TopicRepositorySource(r.Context(), found.ID)
	if err != nil {
		a.fail(w, r, "could not read clone repository source", err)
		return
	}
	if source != nil {
		// Credential delivery cannot bind retained endpoints to a different deployment.
		if err := source.ValidateProject(project); err != nil {
			a.fail(w, r, "invalid retained clone repository source", err)
			return
		}
	}
	auth.WriteJSON(w, http.StatusOK, cloneCredentialResponse{Project: project, Source: source, Repo: found.Repo, Token: token})
}

// survivingTopicsRequest names the topics a node found sandbox resources for
// on its own disk. It asks about those and nothing else, because those are the
// only ones it could act on.
// Topics is a pointer so that a body with no list at all is refused rather
// than read as "asking about nothing". The two are opposite instructions —
// the asker deletes whatever is missing from the answer — and a hub that
// answered `{"surviving":[]}` to a malformed request would be telling a node
// to wipe its machine.
type survivingTopicsRequest struct {
	Topics *[]string `json:"topics"`
}

// survivingTopicsResponse is which of the asked-about topics this hub still
// has. It is the claim SBX-19's startup reap needs and cannot work out for
// itself: what the node keeps — prepared marks, project overlays, its
// credential — describes disks rather than membership and is legitimately
// absent partway through a healthy topic's life, so the only thing that can
// say a VM on its disk belongs to a topic that still exists is the hub that
// owns the topics. node.ReapUnclaimedSandboxes has the long form.
//
// A topic is surviving if the hub has a row for it, on any node. Deliberately
// not "on the asking node": a node that re-enrolled is a new node id with no
// topics at all, and its predecessor's topics — and the VMs on the disk it
// inherited — are alive and reachable in the operator's list. Answering per
// node would tell such a node that every topic on its machine was gone, which
// is the machine wipe this endpoint exists to make impossible. What the reap
// needs to know is whether the topic still exists, not whose it is.
//
// Answering across nodes costs nothing in leaked resources, because a topic
// never changes node: `topics.node_id` is written once by Store.CreateTopic
// and by nothing else — no UPDATE touches it, there is no move, reassign or
// re-place route. So "some other node still has it" cannot describe a topic that left this
// machine behind, and there is no leftover this answer keeps alive.
//
// Every topic is answered for, archived or not; archiving takes no topic
// away. Filtering on it could only ever narrow a claim — and a claim narrowed by mistake is a deletion, of
// the snapshot an archived topic is restored from.
type survivingTopicsResponse struct {
	Surviving []string `json:"surviving"`
}

// survivingTopics answers which of the topics a node asked about this hub
// still has.
//
// It is a question about the ids the asker names rather than a listing,
// because the reap's question is about the resources in front of it: "is the
// topic this VM belongs to still a topic?" A hub with no row for one has
// forgotten it, and the resources it left are then genuinely nobody's. That is
// the only statement the reap is allowed to delete on.
//
// What it discloses, stated plainly because the answer is not scoped to the
// asker: for each id a node names, one bit — whether this hub has that topic.
// No name, repo, directory, owning node or count travels back, and there is no
// listing to ask for, so a node cannot enumerate: topic ids are 64 bits of
// crypto-random (store.NewID), which is not searchable over a tunnel one
// request at a time. A node can therefore confirm the existence of an id it
// already holds, and learn nothing about any it does not. That is a smaller
// surface than the per-node listing this replaced, which handed a node its own
// topic ids outright.
func (a *API) survivingTopics(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}

	var asked survivingTopicsRequest
	if !read(w, r, &asked) {
		return
	}
	if asked.Topics == nil {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "name the topics to ask about"})

		return
	}

	all, err := a.Store.Topics(r.Context())
	if err != nil {
		a.log().Error("reading the topics", "node", nodeID, "error", err)
		auth.WriteJSON(w, http.StatusInternalServerError,
			auth.Problem{Error: "could not read the topics"})

		return
	}

	held := make(map[string]bool, len(all))
	for _, topic := range all {
		held[topic.ID] = true
	}

	surviving := []string{}
	for _, id := range *asked.Topics {
		if held[id] {
			surviving = append(surviving, id)
		}
	}

	auth.WriteJSON(w, http.StatusOK, survivingTopicsResponse{Surviving: surviving})
}

func reportingNode(w http.ResponseWriter, r *http.Request) (string, bool) {
	nodeID, ok := nodes.Reporting(r.Context())
	if !ok {
		auth.WriteJSON(w, http.StatusForbidden,
			auth.Problem{Error: "node control requests arrive over a node's own tunnel"})
	}
	return nodeID, ok
}

// recordDenials takes a sandboxed topic's aggregated network denials — one VM
// per topic. The report is validated
// against the reporting node's own topics and folded into the hub's durable
// per-destination aggregate, which is what SBX-14's panel and badge read: the
// hub is the durable home, so a denial stays visible when nobody watched it
// happen and after the node forgets its own running totals.
func (a *API) recordDenials(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	var denials protocol.TopicDenials
	if !read(w, r, &denials) {
		return
	}
	if denials.TopicID == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a denial report names the topic it is about"})
		return
	}
	topic, found, err := a.Store.FindTopic(r.Context(), denials.TopicID)
	if err != nil {
		a.fail(w, r, "could not read that topic", err)
		return
	}
	if !found || topic.NodeID != nodeID {
		// A topic this node does not run is one it has nothing to say about,
		// answered like one that does not exist so a probe learns nothing.
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "no such topic on this node"})
		return
	}
	if err := a.Store.RecordTopicDenials(
		r.Context(), denials.TopicID, denials.Hosts, denials.Saturation,
	); err != nil {
		a.fail(w, r, "could not record those denials", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// recordProvenance stores the config a sandboxed topic's VM was just built
// from — the durable half of SBX-18's `config changed` badge. The node reports
// it after every successful build or reset, and the hub keeps the latest set
// on the topic row: the hub is the durable home because the node persists no
// topic state by design, and a badge fed from a node's memory would forget the
// build on the next daemon restart. Validated like a denial report: only the
// topic's own node may write it.
func (a *API) recordProvenance(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	var provenance protocol.TopicProvenance
	if !read(w, r, &provenance) {
		return
	}
	if provenance.TopicID == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a provenance report names the topic it is about"})
		return
	}
	if provenance.RuntimeConfigHash == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a provenance report carries the built runtime config hash"})
		return
	}
	topic, found, err := a.Store.FindTopic(r.Context(), provenance.TopicID)
	if err != nil {
		a.fail(w, r, "could not read that topic", err)
		return
	}
	if !found || topic.NodeID != nodeID {
		// A topic this node does not run is one it has nothing to say about,
		// answered like one that does not exist so a probe learns nothing.
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "no such topic on this node"})
		return
	}
	if _, err := a.Store.SetTopicProvenance(
		r.Context(), provenance.TopicID, provenance.RuntimeConfigHash, provenance.HostCommit,
	); err != nil {
		a.fail(w, r, "could not record that provenance", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) recordNetworkApplied(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	var applied protocol.TopicNetworkApplied
	if !read(w, r, &applied) {
		return
	}
	if applied.TopicID == "" || applied.AppliedAt.IsZero() || applied.Allow == nil {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "an applied network report names its topic, time, and rules"})
		return
	}
	topic, found, err := a.Store.FindTopic(r.Context(), applied.TopicID)
	if err != nil {
		a.fail(w, r, "could not read that topic", err)
		return
	}
	if !found || topic.NodeID != nodeID {
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "no such topic on this node"})
		return
	}
	if err := store.ValidateFleetNetworkAllow(applied.FleetAllow); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
		return
	}
	instance, reported := nodes.ReportingInstance(r.Context())
	node, connected := a.Nodes.Get(nodeID)
	reportConnection, hasConnection := r.Context().Value(fleetReportingConnection{}).(nodes.Connected)
	// Old daemon connections cannot publish boot evidence after replacement.
	if !reported || !connected || node.InstanceID != instance || !hasConnection || reportConnection.InstanceID != instance || reportConnection.Record.ID != nodeID || reportConnection.BaseURL != node.BaseURL || r.Context().Err() != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	_, err = a.Nodes.WithConnection(r.Context(), node, func(ctx context.Context) error {
		return a.Store.RecordTopicNetworkApplied(ctx, applied.TopicID, applied)
	})
	if err != nil {
		a.fail(w, r, "could not record that applied network policy", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// recordLifecycleReport applies one node progress report to the topic's
// durable lifecycle. Ownership, operation, generation, daemon instance and
// sequence are all checked in the store's transaction; what this handler adds
// is who is asking (the tunnel says) and how a verdict is answered.
//
// Every verdict the store reaches is acknowledged with 204 — an exact
// duplicate is already applied, a stale report is history nothing will
// change, and a conflicting sequence reuse is a node-side bug retrying
// cannot fix, so it is logged loudly and dropped rather than bounced into
// the reporter's retry loop. Only a store failure answers 5xx, which is the
// one case asking again can help.
func (a *API) recordLifecycleReport(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	instance, _ := nodes.ReportingInstance(r.Context())

	var report protocol.LifecycleProgressReport
	if !read(w, r, &report) {
		return
	}
	if report.TopicID == "" || report.OperationID == "" || report.Daemon == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a lifecycle report names its topic, operation and daemon"})
		return
	}

	topic, found, err := a.Store.FindTopic(r.Context(), report.TopicID)
	if err != nil {
		a.fail(w, r, "could not read that topic", err)
		return
	}
	if !found || topic.NodeID != nodeID {
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "no such topic on this node"})
		return
	}

	applied, err := a.Store.ApplyLifecycleProgress(r.Context(), report.TopicID, lifecycle.Progress{
		RelayProxy:         report.RelayProxy,
		RelayLeafExpiresAt: report.RelayLeafExpiresAt,
		SandboxStorage:     report.SandboxStorage,
		OperationID:        report.OperationID,
		Generation:         report.Generation,
		Daemon:             report.Daemon,
		Seq:                report.Seq,
		Status:             lifecycle.Status(report.Status),
		Phase:              report.Phase,
		Failure:            failureRecord(report.Failure),
		Retained:           lifecycle.State(report.Retained),
		Digest:             report.Digest,
		BaseVersion:        report.BaseVersion,
		Profile:            profileRecord(report.Profile),
		Cleanup:            report.Cleanup,
		Warnings:           report.Warnings,
	}, instance)
	switch {
	case err == nil:
	case errors.Is(err, lifecycle.ErrStaleReport):
		// History. Applied state already moved past it; acknowledged so the
		// node stops carrying it.
	case errors.Is(err, store.ErrReportConflict), errors.Is(err, lifecycle.ErrInvalidReport), errors.Is(err, store.ErrSandboxStorage):
		// A protocol bug on the node's side: retrying cannot fix a reused
		// sequence or a malformed report, so it is dropped — loudly.
		a.log().Error("a lifecycle report conflicts with what was already applied",
			"topic", report.TopicID, "operation", report.OperationID, "error", err)
	case errors.Is(err, store.ErrNoLifecycle):
		// A report about a topic that has no lifecycle record cannot invent
		// one; progress is only ever about an operation the hub created.
		a.log().Warn("a lifecycle report arrived for a topic with no record",
			"topic", report.TopicID, "operation", report.OperationID)
	default:
		a.fail(w, r, "could not apply that lifecycle report", err)
		return
	}

	// Successful preparation is the first point at which a new project's root
	// image is cached and its digest is durable. Checking at acceptance would
	// defer the first build indefinitely. Failed preparation supplies no image.
	if err == nil && applied.Op.Status == lifecycle.StatusSucceeded {
		switch applied.Op.Kind {
		case lifecycle.KindPrepare, lifecycle.KindActivate, lifecycle.KindRecreate, lifecycle.KindSuspend:
			claimed, claimErr := a.Store.ClaimGoldenCheck(r.Context(), topic.ID, applied.Op.ID)
			if claimErr != nil {
				a.log().Warn("could not claim Docker cache check", "topic", topic.ID, "error", claimErr)
			}
			if node, connected := a.Nodes.Get(nodeID); connected && claimed {
				a.dispatchGoldenCheck(r.Context(), node, topic.ProjectID, topic.Dir, "check", protocol.GoldenImage{})
			}
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// recordLifecycleIdleStop applies autonomous evidence only from the daemon
// instance currently authenticated by this tunnel. Store ordering makes an
// exact duplicate idempotent and rejects older, conflicting, or stale-
// generation reports; as with progress, settled protocol verdicts are
// acknowledged so retrying cannot turn history into work.
func (a *API) recordLifecycleIdleStop(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := reportingNode(w, r)
	if !ok {
		return
	}
	instance, _ := nodes.ReportingInstance(r.Context())

	var report protocol.LifecycleIdleStopReport
	if !read(w, r, &report) {
		return
	}
	if report.TopicID == "" || report.Daemon == "" || report.Seq == 0 || report.Generation == 0 ||
		report.ObservedOperationID == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "an idle-stop report names its topic, daemon, sequence, generation and observed operation"})
		return
	}

	topic, found, err := a.Store.FindTopic(r.Context(), report.TopicID)
	if err != nil {
		a.fail(w, r, "could not read that topic", err)
		return
	}
	if !found || topic.NodeID != nodeID {
		auth.WriteJSON(w, http.StatusNotFound,
			auth.Problem{Error: "no such topic on this node"})
		return
	}
	if report.Daemon != instance {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	_, err = a.Store.ApplyLifecycleIdleStop(
		r.Context(), report.TopicID, report.Daemon, report.ObservedOperationID, report.Seq, report.Generation,
	)
	switch {
	case err == nil:
	case errors.Is(err, lifecycle.ErrStaleReport):
		// Not an error to the node, which cannot mend it; logged so a topic
		// that stays ready after its VM stopped can be diagnosed.
		a.log().Warn("ignored a stale lifecycle idle-stop report",
			"topic", report.TopicID, "operation", report.ObservedOperationID, "daemon", report.Daemon,
			"seq", report.Seq, "error", err)
	case errors.Is(err, store.ErrReportConflict), errors.Is(err, lifecycle.ErrInvalidReport):
		a.log().Error("a lifecycle idle-stop report conflicts with what was already applied",
			"topic", report.TopicID, "error", err)
	case errors.Is(err, store.ErrNoLifecycle):
		a.log().Warn("a lifecycle idle-stop report arrived for a topic with no record",
			"topic", report.TopicID)
	default:
		a.fail(w, r, "could not apply that lifecycle idle-stop report", err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// profileRecord is the wire profile as the store keeps it.
func profileRecord(p *protocol.ExecutionProfile) *lifecycle.Profile {
	if p == nil {
		return nil
	}
	record := &lifecycle.Profile{Image: p.Image, Dockerfile: p.Dockerfile}
	for _, harness := range p.Harnesses {
		record.Harnesses = append(record.Harnesses, string(harness))
	}
	return record
}

// failureRecord is the wire failure as the store keeps it.
func failureRecord(f *protocol.LifecycleFailure) *lifecycle.Failure {
	if f == nil {
		return nil
	}

	return &lifecycle.Failure{
		Category:   string(f.Category),
		Code:       f.Code,
		Message:    f.Message,
		Phase:      f.Phase,
		Retryable:  f.Retryable,
		At:         store.Stamp(f.At),
		Generation: f.Generation,
		ReportSeq:  f.ReportSeq,
	}
}
