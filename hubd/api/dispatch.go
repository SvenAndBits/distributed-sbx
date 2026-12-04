package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Delivery of accepted lifecycle operations to their nodes.
//
// The queue is durable — an operation is pending until its node's 202 or a
// first applied report — and delivery rides the drain the deletion backlog
// already rides: kicked after the commit that creates an operation, and by
// every look at the overview, which is also within a poll of any node
// reconnecting. The node makes redelivery idempotent by topic and operation
// id, so asking twice is safe and asking again is the whole retry story.
// Transport trouble changes nothing durable: intent waits, and silence never
// becomes failure.

// deliverLifecycle asks each pending operation's node to take it, and records
// the acceptance that empties the queue. Runs inside the drain's single
// flight.
func (a *API) deliverLifecycle(ctx context.Context, halt <-chan struct{}) {
	a.releaseAbandonedCheckoutReads(ctx, halt)
	pending, err := a.Store.PendingLifecycleDeliveries(ctx)
	if err != nil {
		a.log().Warn("could not read the lifecycle delivery queue", "error", err)

		return
	}

	for _, operation := range pending {
		select {
		case <-halt:
			return
		case <-ctx.Done():
			return
		default:
		}

		if a.deliverOneLifecycle(ctx, operation) == lifecycleDeliveryRefused {
			a.abandonLifecycleDelivery(
				context.WithoutCancel(ctx), operation.TopicID, operation.OperationID,
				"the node did not take custody of the lifecycle operation",
			)
		}
	}
}

type lifecycleDelivery uint8

const (
	lifecycleDeliveryUncertain lifecycleDelivery = iota
	lifecycleDeliveryAccepted
	lifecycleDeliveryRefused
	lifecycleDeliveryConfigFailure
)

// deliverOneLifecycle puts one accepted operation into its node's custody and
// distinguishes an explicit refusal from transport uncertainty. Taking custody
// starts the command asynchronously, so this same path serves initial delivery
// and redispatch.
func (a *API) deliverOneLifecycle(ctx context.Context, operation store.PendingOperation) lifecycleDelivery {
	node, connected := a.Nodes.Get(operation.NodeID)
	if !connected {
		// Nothing was tried: durable intent waits for the machine, and
		// the reconnect-adjacent drain asks again when it is back.
		return lifecycleDeliveryUncertain
	}

	if operation.Kind == lifecycle.KindPrepare || operation.Kind == lifecycle.KindRecreate {
		ctx = context.WithValue(ctx, checkoutReadKey{}, &checkoutReadRequest{operation: operation.OperationID, topic: operation.TopicID})
	}
	command, err := a.lifecycleCommand(ctx, operation)
	if err != nil {
		if errors.Is(err, errSandboxConfiguration) || errors.Is(err, errRepositorySource) || errors.Is(err, store.ErrRelayPortClash) || errors.Is(err, store.ErrRelayTopicID) {
			a.releaseCheckoutRead(ctx, node, operation.OperationID)
			code := "config_unreadable"
			// Missing provider metadata is a failed preparation input, not
			// uncertainty about whether the node accepted a command.
			if errors.Is(err, errRepositorySource) {
				code = "repository_source_unavailable"
			}
			if _, failure := a.Store.AbandonLifecycleOperation(ctx, operation.TopicID, operation.OperationID, lifecycle.Failure{
				Category: "configuration", Code: code, Message: err.Error(), At: store.Stamp(a.now()),
			}); failure != nil {
				a.log().Warn("could not record configuration failure", "topic", operation.TopicID, "error", failure)
			}
			return lifecycleDeliveryConfigFailure
		}
		a.log().Warn("could not assemble a lifecycle command",
			"topic", operation.TopicID, "operation", operation.OperationID, "error", err)

		// Transport uncertainty retains the read for same-operation redelivery.
		return lifecycleDeliveryUncertain
	}

	if err := a.relayGuestTLS(ctx, &command); err != nil {
		a.releaseCheckoutRead(ctx, node, operation.OperationID)
		if _, failure := a.Store.AbandonLifecycleOperation(ctx, operation.TopicID, operation.OperationID, lifecycle.Failure{
			Category: "configuration", Code: "relay_guest_trust_unavailable", Message: err.Error(), At: store.Stamp(a.now()),
		}); failure != nil {
			a.log().Warn("could not record relay trust failure", "topic", operation.TopicID, "error", failure)
		}
		return lifecycleDeliveryConfigFailure
	}
	var accepted protocol.LifecycleCommandAccepted
	callCtx, cancel := context.WithTimeout(ctx, nodeTimeout)
	err = a.sendJSON(callCtx, node, http.MethodPost, "/topic-lifecycle", command, &accepted)
	cancel()
	if err != nil {
		if errors.Is(err, errSandboxConfiguration) {
			a.releaseCheckoutRead(ctx, node, operation.OperationID)
			if _, failure := a.Store.AbandonLifecycleOperation(ctx, operation.TopicID, operation.OperationID, lifecycle.Failure{Category: "configuration", Code: "command_too_large", Message: fmt.Sprintf("topic %s operation %s: %s", operation.TopicID, operation.OperationID, err), At: store.Stamp(a.now())}); failure != nil {
				a.log().Warn("could not record oversized command failure", "topic", operation.TopicID, "operation", operation.OperationID, "error", failure)
			}
			return lifecycleDeliveryConfigFailure
		}
		var refused nodeResponseError
		if errors.As(err, &refused) {
			a.releaseCheckoutRead(ctx, node, operation.OperationID)
			return lifecycleDeliveryRefused
		}
		// An unreachable node leaves the operation pending, and the next
		// drain asks again.
		a.log().Warn("a lifecycle command was not accepted",
			"topic", operation.TopicID, "operation", operation.OperationID, "error", err)

		return lifecycleDeliveryUncertain
	}
	if accepted.TopicID != operation.TopicID || accepted.OperationID != operation.OperationID {
		a.log().Warn("a node acknowledged the wrong lifecycle operation",
			"topic", operation.TopicID, "operation", operation.OperationID,
			"acknowledged", accepted.OperationID)

		return lifecycleDeliveryUncertain
	}

	if err := a.Store.MarkLifecycleAccepted(ctx, operation.TopicID, operation.OperationID); err != nil {
		a.log().Warn("could not record a lifecycle acceptance",
			"topic", operation.TopicID, "operation", operation.OperationID, "error", err)
	}
	// Only now, with the node committed to replacing the VM: whatever held in
	// the old one is not known to hold in the new one, and the node reports it
	// again if it does. Cleared before the node accepted, a refused restart
	// would take a standing notice off a VM that never changed. Restart, Start
	// and Destroy & recreate all reach the node through here.
	if operation.Kind == lifecycle.KindRestart || operation.Kind == lifecycle.KindRecreate {
		if err := a.Store.ClearTopicNotices(ctx, operation.TopicID); err != nil {
			a.log().Warn("could not close the notices of a topic whose sandbox is being replaced",
				"topic", operation.TopicID, "operation", operation.OperationID, "error", err)
		}
	}
	return lifecycleDeliveryAccepted
}

func (a *API) releaseCheckoutRead(ctx context.Context, node nodes.Connected, operation string) {
	lease, _ := ctx.Value(checkoutReadKey{}).(*checkoutReadRequest)
	if lease == nil || !lease.started {
		return
	} // No file request could have acquired a preparation lease.
	a.sendCheckoutReadRelease(context.WithoutCancel(ctx), node, operation)
}

// lifecycleCommand assembles what the node is told: the hub-assigned
// identities, the topic's facts from the hub's own row, and the profile with
// the hash the node's acceptance pins.
func (a *API) lifecycleCommand(
	ctx context.Context, operation store.PendingOperation,
) (protocol.LifecycleCommand, error) {
	// The pinned command protects an in-flight operation from later edits to
	// checkout config, hub relay settings and the topic's mutable profile.
	pinned, err := a.Store.LifecycleCommand(ctx, operation.TopicID, operation.OperationID)
	if err != nil {
		return protocol.LifecycleCommand{}, fmt.Errorf("read pinned lifecycle command: %w", err)
	}
	if pinned != nil {
		return *pinned, nil
	}
	topic, found, err := a.Store.FindTopic(ctx, operation.TopicID)
	if err != nil {
		return protocol.LifecycleCommand{}, fmt.Errorf("read topic %s: %w", operation.TopicID, err)
	}
	if !found {
		return protocol.LifecycleCommand{}, fmt.Errorf("topic %s is gone", operation.TopicID)
	}

	snap, found, err := a.Store.Lifecycle(ctx, operation.TopicID)
	if err != nil {
		return protocol.LifecycleCommand{}, fmt.Errorf("read topic %s lifecycle: %w", operation.TopicID, err)
	}
	if !found {
		return protocol.LifecycleCommand{}, fmt.Errorf("topic %s has no lifecycle record", operation.TopicID)
	}

	storage, err := a.Store.SandboxStorageCommand(ctx, operation.TopicID, operation.OperationID)
	if err != nil {
		return protocol.LifecycleCommand{}, fmt.Errorf("read pinned storage command: %w", err)
	}
	revision, err := a.Store.LifecycleCommandRevision(ctx, operation.TopicID, operation.OperationID)
	if err != nil {
		return protocol.LifecycleCommand{}, fmt.Errorf("read pinned command revision: %w", err)
	}
	imageTag, err := a.Store.LifecycleCommandImageTag(ctx, operation.TopicID, operation.OperationID)
	if err != nil {
		return protocol.LifecycleCommand{}, fmt.Errorf("read pinned image version: %w", err)
	}
	project, err := a.projectDescriptor(ctx, topic.ProjectID)
	if err != nil {
		return protocol.LifecycleCommand{}, err
	}
	if operation.Kind == lifecycle.KindRearmRelay {
		// Maintenance uses the running boot's authority, even if the checkout
		// or accepted deployment settings changed after that boot.
		armed := snap.ArmedRelay
		if armed.Generation != operation.Generation || armed.Relay == nil || len(armed.Leases) == 0 {
			return protocol.LifecycleCommand{}, errors.New("relay re-arm has no matching armed boot")
		}
		command := protocol.LifecycleCommand{Project: project, Revision: revision, TopicID: topic.ID, OperationID: operation.OperationID, Kind: protocol.OperationRearmRelay, Generation: operation.Generation, Relay: armed.Relay, Repo: topic.Repo, Dir: topic.Dir, Profile: profileWire(snap.Profile), ProfileHash: profileHash(snap.Profile)}
		for _, lease := range armed.Leases {
			command.RelayLeases = append(command.RelayLeases, protocol.RelayLeaseBoot{Key: lease.Key, Subdomain: lease.Subdomain, Port: lease.Port, Address: lease.Address})
		}
		pinned, err := a.Store.PinLifecycleCommand(ctx, command, nil)
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("pin relay re-arm: %w", err)
		}
		return pinned, nil
	}
	var source *protocol.RepositorySource
	if operation.Kind == lifecycle.KindPrepare || operation.Kind == lifecycle.KindRestart || operation.Kind == lifecycle.KindRecreate {
		source, err = a.topicRepositorySource(ctx, topic, true)
		if err != nil {
			return protocol.LifecycleCommand{}, err
		}
		// Source refresh may verify a previously unknown upstream ID. The
		// command and its pinned SSH authority must carry that same identity.
		project, err = a.projectDescriptor(ctx, topic.ProjectID)
		if err != nil {
			return protocol.LifecycleCommand{}, err
		}
		// Caller validation: sandbox builders require an upstream project ID
		// for their project-specific key (IDL 0050). Ad-hoc sandboxes never build.
		if topic.ProjectID != 0 && project.UpstreamID == nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("%w: project %s upstream project ID could not be resolved; check linked-account or project-credential access and retry", errRepositorySource, project.Namespace)
		}
	}
	var effective *protocol.EffectiveSandboxConfig
	// Stop operations need no checkout bytes. Reading them here would both
	// block cleanup on a missing/foreign checkout and bypass source validation.
	if operation.Kind == lifecycle.KindPrepare || operation.Kind == lifecycle.KindRestart || operation.Kind == lifecycle.KindRecreate {
		node, connected := a.Nodes.Get(topic.NodeID)
		if !connected {
			return protocol.LifecycleCommand{}, errNodeAway
		}
		// Resolve fresh image capabilities against this operation's pin, not
		// the topic row a later reset can change. Restart retains its profile.
		topic.ImageTag = imageTag
		effective, _, err = a.composeSourceConfigOnNode(ctx, topic, node, operation.Kind == lifecycle.KindRestart, source, nil)
	}
	if err != nil {
		return protocol.LifecycleCommand{}, err
	}
	var leases []protocol.RelayLeaseDeclaration
	var relay *protocol.RelayAuthority
	var bootLeases []protocol.RelayLeaseBoot
	mcp := false
	claudeDesktop := false
	if operation.Kind == lifecycle.KindPrepare || operation.Kind == lifecycle.KindRestart || operation.Kind == lifecycle.KindRecreate {
		settings, err := a.Store.MCPSettings(ctx, topic.ID)
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("read topic %s MCP settings: %w", topic.ID, err)
		}
		mcp = settings.Enabled
		claudeDesktop, err = a.Store.TopicClaudeDesktop(ctx, topic.ID)
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("read topic %s Claude Desktop switch: %w", topic.ID, err)
		}
		cfg, err := sandbox.Decode(effective.YAML)
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("decode effective sandbox config: %w", err)
		}
		for _, lease := range cfg.Relay.Leases {
			leases = append(leases, protocol.RelayLeaseDeclaration{
				Key: lease.Key, Subdomain: lease.Subdomain, Port: lease.Port, Address: lease.Address, Env: lease.Env,
			})
			if a.relayEnabled() {
				bootLeases = append(bootLeases, protocol.RelayLeaseBoot{Key: lease.Key, Subdomain: lease.Subdomain, Port: lease.Port, Address: lease.Address})
			}
		}
		if a.relayEnabled() {
			relay = &protocol.RelayAuthority{Authority: a.Relay.Config.Host, Scheme: a.Relay.Config.Scheme}
		}
	}
	command := protocol.LifecycleCommand{
		Project:        project,
		Source:         source,
		Revision:       revision,
		SandboxStorage: storage,
		// The pin the node boots, copied onto this operation when it was
		// accepted, beside the storage command for the same reason: it is
		// topic state the node holds none of. The profile hash deliberately
		// excludes it — the tag is not part of what the project declares.
		ImageTag:               imageTag,
		TopicID:                operation.TopicID,
		OperationID:            operation.OperationID,
		Kind:                   protocol.OperationKind(operation.Kind),
		Generation:             operation.Generation,
		EffectiveSandboxConfig: effective,
		Profile:                profileWire(snap.Profile),
		Relay:                  relay,
		RelayLeases:            bootLeases,
		Repo:                   topic.Repo,
		Dir:                    topic.Dir,
		ProfileHash:            profileHash(snap.Profile),
		Cleanup:                snap.RecreateCleanup,
		MCP:                    mcp,
		ClaudeDesktop:          claudeDesktop,
	}
	pinnedCommand, err := a.Store.PinLifecycleCommand(ctx, command, leases)
	if err != nil {
		return protocol.LifecycleCommand{}, fmt.Errorf("pin lifecycle command: %w", err)
	}
	return pinnedCommand, nil
}

func profileWire(profile store.ExecutionProfile) protocol.ExecutionProfile {
	wire := protocol.ExecutionProfile{
		Image:      profile.Image,
		Dockerfile: profile.Dockerfile,
	}
	for _, harness := range profile.Harnesses {
		wire.Harnesses = append(wire.Harnesses, protocol.Harness(harness))
	}

	return wire
}

// profileHash pins the profile a command was issued against, so the node's
// acceptance can tell a config that changed underneath an interrupted
// operation. Canonical JSON of the wire shape, hashed; the value only ever
// compares equal or not.
func profileHash(profile store.ExecutionProfile) string {
	canonical, err := json.Marshal(profileWire(profile))
	if err != nil {
		// The shape is three strings and a list; it cannot fail to encode.
		panic(err)
	}
	sum := sha256.Sum256(canonical)

	return hex.EncodeToString(sum[:])
}
