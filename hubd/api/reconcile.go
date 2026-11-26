package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// Reconnect reconciliation: when a node comes back, the hub asks it what the
// machine can prove about each project-backed topic it holds there, and
// applies the answers — completing operations a dead daemon left behind,
// establishing state for topics from before durable lifecycle, and failing
// records the environment no longer backs. Reconciliation never creates work;
// after it, the ordinary drain delivers whatever is still owed.

// NodeConnected is the enroller's barrier: it takes the node gate before the
// tunnel enters the registry, then reconciles the registered connection before
// admitting lifecycle and SSH delivery. Draining then uses its own operation gates. Only a
// reconciliation the hub could not carry out — the node unreachable, the store
// failing — disconnects the tunnel; evidence the hub cannot apply is settled
// in applyReconcile, because the node would only send it again.
func (a *API) NodeConnected(node nodes.Connected, registered <-chan struct{}) <-chan struct{} {
	gate := a.gate(node.Record.ID)
	barrier := &sshReconciliation{node: node, done: make(chan struct{})}
	gate.sshMu.Lock()
	gate.sshBarrier = barrier
	gate.sshMu.Unlock()
	// Instance changes invalidate relay grants before registration exposes the node.
	if a.Relay != nil {
		a.Relay.NodeConnected(node)
	}
	ready := make(chan struct{})
	halt, going := a.beginDraining()
	if !going {
		close(barrier.done)
		close(ready)
		return ready
	}
	gate.mu.Lock()

	// Its own context, never the tunnel handshake's: stopping is the halt
	// channel so Stop can wait. The registration signal prevents the inventory
	// request from racing ahead of Registry.Connect.
	//nolint:contextcheck // deliberately detached; see above
	go func() {
		defer a.WakeFleetRequests()
		defer func() {
			close(ready)
			a.drains.Done()
		}()
		// Reconciliation scales with the topic count. Bound individual network
		// requests, not the whole inventory, so a large fleet does not reconnect
		// forever without applying its evidence. Stop still cancels pending I/O.
		ctx, cancel := context.WithCancel(context.Background())
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			select {
			case <-halt:
				cancel()
			case <-ctx.Done():
			}
		}()
		defer func() {
			cancel()
			<-watchDone
		}()
		disconnect := false
		reconciled := func() bool {
			defer gate.mu.Unlock()
			// Wake SSH even on failure, but never mark failed reconciliation ready.
			// This closes before drain: delivery may itself need the SSH broker.
			defer close(barrier.done)
			select {
			case <-registered:
			case <-ctx.Done():
				return false
			}
			if err := a.reconciliationCurrent(ctx, node); err != nil {
				return false
			}
			// Release abandoned reads before reconciliation reads a checkout:
			// a queued cache writer blocks every later shared read until release.
			a.releaseAbandonedCheckoutReads(ctx, halt)
			// A daemon that came back reports a condition of its own — what it
			// can read, what it can broker — again on the first request that
			// meets it, so what it said before it went is closed here. After the
			// guard above: a stale connection's goroutine must not wipe what the
			// current one has already reported.
			if err := a.Store.ClearNodeNotices(ctx, node.Record.ID); err != nil {
				a.log().Warn("could not close a reconnected node's notices", "node", node.Record.ID, "error", err)
			}
			a.catchUpProjectMoves(ctx, node)
			if err := a.reconcileLifecycles(ctx, node); err != nil {
				// Caller authority: Stop/replacement is not a failed current
				// connection and must not disconnect it as a reconciliation fault.
				if a.reconciliationCurrent(ctx, node) != nil {
					return false
				}
				a.log().Warn("a node's lifecycle reconciliation failed",
					"node", node.Record.ID, "error", err)
				disconnect = true
				return false
			}
			current, err := a.Nodes.WithConnection(ctx, node, func(ctx context.Context) error {
				// Caller authority: Stop cannot mark the SSH barrier ready.
				if err := ctx.Err(); err != nil {
					return fmt.Errorf("custody retry canceled: %w", err)
				}
				if err := a.Store.RetrySandboxCustody(ctx, node.Record.ID); err != nil {
					return fmt.Errorf("retry sandbox custody: %w", err)
				}
				barrier.reconciled = true
				return nil
			})
			if err != nil {
				// Caller authority: cancellation while retrying custody is not
				// a store failure or permission to disconnect another connection.
				if a.reconciliationCurrent(ctx, node) != nil {
					return false
				}
				a.log().Warn("could not retry sandbox custody", "node", node.Record.ID, "error", err)
				disconnect = true
				return false
			}
			return current
		}()
		// Close the SSH barrier and release the API gate before closing a tunnel;
		// its teardown may wait for the very SSH requests this barrier holds.
		if disconnect {
			a.Nodes.DisconnectConnection(node)
		}
		// Cleanup takes the same node gate; reconciliation must release it first.
		if reconciled {
			drainCtx, drainCancel := reconciliationDrainContext(ctx)
			defer drainCancel()
			a.drain(drainCtx, halt)
		}
	}()
	return ready
}

// Keep this phase budget separate from the cancellation-only reconnect parent.
// The small call-budget seam lets tests check the full minute without waiting it.
func reconciliationDrainContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, drainTimeout)
}

// reconciliationCurrent checks caller authority between bounded requests.
// Replacement is not eager cancellation: an in-flight provider request may
// finish, but its former connection cannot start further work or commit evidence.
func (a *API) reconciliationCurrent(ctx context.Context, node nodes.Connected) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("reconciliation canceled: %w", err)
	}
	current, connected := a.Nodes.Get(node.Record.ID)
	if !connected || current.BaseURL != node.BaseURL || current.InstanceID != node.InstanceID {
		return errors.New("reconciliation connection was replaced")
	}
	return nil
}

// reconcileLifecycles asks one connected node for its inventory snapshot and
// applies it.
func (a *API) reconcileLifecycles(ctx context.Context, node nodes.Connected) error {
	continuation := func() error { return a.reconciliationCurrent(ctx, node) }
	if err := continuation(); err != nil {
		return err
	}
	everything, err := a.Store.Topics(ctx)
	if err != nil {
		return fmt.Errorf("read topics: %w", err)
	}
	query := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{}}
	byID := make(map[string]store.Topic)
	configFailures := make(map[string]*protocol.LifecycleFailure)
	sources := make(map[string]*protocol.RepositorySource)
	type sourceResult struct {
		discovery repositoryDiscovery
		err       error
	}
	// Only discovery outcomes are shared. Each topic's retained binding and
	// guarded initialization remain independent of siblings and other nodes.
	discovered := make(map[repositorySourceIdentity]sourceResult)
	for _, topic := range everything {
		if err := continuation(); err != nil {
			return err
		}
		if topic.NodeID != node.Record.ID {
			// Other machines' topics are not this node's to answer for.
			continue
		}
		byID[topic.ID] = topic
		var projectRecord store.Project
		var source *protocol.RepositorySource
		// Ad-hoc sandboxes reconcile lifecycle custody without repository discovery.
		if topic.ProjectID != 0 {
			projectRecord, err = a.Store.Project(ctx, topic.ProjectID)
			if err != nil {
				return fmt.Errorf("read %s repository identity: %w", topic.ID, err)
			}
			source, err = a.Store.TopicRepositorySource(ctx, topic.ID)
			// Retained declaration errors are topic source evidence. SQL/read failures
			// still abort reconciliation; neither case permits provider rediscovery.
			if err != nil && !errors.Is(err, store.ErrInvalidRetainedRepositorySource) {
				return fmt.Errorf("read %s repository source: %w", topic.ID, err)
			}
			if source == nil && err == nil {
				identity := sourceIdentity(projectRecord)
				result, found := discovered[identity]
				if !found {
					result.discovery, result.err = a.discoverRepositorySource(ctx, topic.ProjectID, continuation)
					if err := continuation(); err != nil {
						return err
					}
					updated, err := a.Store.Project(ctx, topic.ProjectID)
					if err != nil {
						return fmt.Errorf("read discovered %s repository identity: %w", topic.ID, err)
					}
					// Caller authority: only this lookup's verified unknown-ID promotion
					// may change the cache key. Another project's upstream ID is refused.
					current := sourceIdentity(updated)
					promotedIdentity := identity
					promotedIdentity.upstreamID = result.discovery.responseID
					promoted := identity.upstreamID == 0 && result.err == nil && result.discovery.responseID != 0 && current == promotedIdentity
					if result.discovery.identity != identity || (current != identity && !promoted) {
						return store.ErrRepositorySourceConflict
					}
					identity = current
					projectRecord = updated
					discovered[identity] = result
				}
				source, err = result.discovery.source, result.err
				if source != nil && err == nil {
					current, initErr := a.Nodes.WithConnection(ctx, node, func(ctx context.Context) error {
						// Caller authority: Stop cannot initialize a topic's binding.
						if err := ctx.Err(); err != nil {
							return fmt.Errorf("repository source initialization canceled: %w", err)
						}
						var err error
						source, err = a.Store.InitializeTopicRepositorySource(ctx, topic.ID, node.Record.ID, projectRecord, *source)
						if err != nil {
							return fmt.Errorf("initialize topic repository source: %w", err)
						}
						return nil
					})
					// A competing invalid retained declaration has the same topic-level
					// failure semantics as one read before discovery. Store/association
					// failures still abort, and never become negative discovery entries.
					if initErr != nil && !errors.Is(initErr, store.ErrInvalidRetainedRepositorySource) {
						return fmt.Errorf("initialize %s repository source: %w", topic.ID, initErr)
					}
					if !current {
						return errors.New("repository discovery came from a replaced connection")
					}
					err = initErr
				}
			} else if source != nil {
				err = source.ValidateProject(projectRecord.Descriptor)
			}
			if err != nil {
				source = nil
				configFailures[topic.ID] = &protocol.LifecycleFailure{Category: protocol.FailureConfiguration, Code: "repository_source_unavailable", Message: err.Error(), At: a.now()}
			}
		}
		sources[topic.ID] = source
		state, _, err := a.Store.Lifecycle(ctx, topic.ID)
		if err != nil {
			return fmt.Errorf("read topic generation for reconciliation: %w", err)
		}
		var pinned *protocol.LifecycleCommand
		if state.Op != nil && (state.Op.Status == lifecycle.StatusAccepted || state.Op.Status == lifecycle.StatusRunning) {
			pinned, err = a.Store.LifecycleCommand(ctx, topic.ID, state.Op.ID)
			if err != nil {
				return fmt.Errorf("read %s in-flight command: %w", topic.ID, err)
			}
		}
		var effective *protocol.EffectiveSandboxConfig
		applied, err := a.Store.AppliedSandboxConfig(ctx, topic.ID)
		if err != nil {
			return fmt.Errorf("read %s applied sandbox configuration: %w", topic.ID, err)
		}
		appliedCurrent := applied != nil && applied.ResourceGeneration == state.ResourceGeneration
		bootPinned := pinned != nil && pinned.Generation == state.Generation && pinned.TopicID == topic.ID && pinned.OperationID == state.Op.ID && (state.Op.Kind == lifecycle.KindPrepare || state.Op.Kind == lifecycle.KindRestart || state.Op.Kind == lifecycle.KindRecreate)
		var expectedBootOperationID string
		switch {
		case bootPinned:
			// The accepted boot owns its original config; an edited checkout
			// cannot turn its terminal inventory evidence into a failure.
			effective = pinned.EffectiveSandboxConfig
			expectedBootOperationID = state.Op.ID
		case appliedCurrent:
			effective = applied.Stamp
			// Runtime ownership is independent of build-history knowledge and of
			// a newer failed boot or relay-maintenance operation.
			expectedBootOperationID = applied.OperationID
		default:
			if configFailures[topic.ID] == nil {
				effective, _, err = a.composeSourceConfigOnNode(ctx, topic, node, true, source, continuation)
				if stopped := continuation(); stopped != nil {
					return stopped
				}
				if err != nil {
					if !errors.Is(err, errSandboxConfiguration) && !errors.Is(err, errRepositorySource) {
						return fmt.Errorf("compose %s during reconciliation: %w", topic.ID, err)
					}
					configFailures[topic.ID] = &protocol.LifecycleFailure{Category: protocol.FailureConfiguration, Code: "config_unreadable", Message: err.Error(), At: a.now()}
				}
			}
		}
		if effective != nil && !bootPinned && !appliedCurrent {
			built, _, recorded, err := a.Store.TopicProvenance(ctx, topic.ID)
			if err != nil {
				return fmt.Errorf("read %s built sandbox provenance: %w", topic.ID, err)
			}
			// A restarted node cannot recover the old preparation's config from
			// the current checkout when the runtime hash differs or was never
			// recorded. Nil leaves non-boot guest operations fail-closed; the
			// config-drift route exposes the mismatch until the next preparation.
			if !recorded || built != effective.RuntimeConfigHash {
				effective = nil
			}
		}
		project := projectRecord.Descriptor
		repo := topic.Repo
		if bootPinned || appliedCurrent {
			generation := state.ResourceGeneration
			if bootPinned {
				generation = pinned.Generation
			}
			project, source, err = a.bootRepository(ctx, topic, generation, expectedBootOperationID, pinned)
			if err != nil && !bootPinned {
				// Resource custody: a Restart that booted its guest and then
				// failed leaves that guest running at the applied boot's
				// generation, but its acknowledgement replaced the applied
				// boot's SSH application and its operation row replaced the
				// applied boot's command. The guest's acknowledged SSH
				// application names the boot that is actually running; only it
				// may stand in. A running VM no acknowledged boot of this
				// generation explains stays a configuration failure.
				ssh, sshErr := a.Store.TopicSSHState(ctx, topic.ID)
				if sshErr == nil && ssh.Applied != nil && ssh.Applied.Binding.BootID != "" &&
					ssh.Applied.Binding.Generation == generation && ssh.Applied.Binding.OperationID != expectedBootOperationID {
					project, source, err = a.bootRepository(ctx, topic, generation, ssh.Applied.Binding.OperationID, nil)
				}
			}
			if err == nil {
				repo = project.Namespace
				// Boot custody owns inventory provenance, even when current-topic
				// discovery fails after a Move or credentials are removed.
				delete(configFailures, topic.ID)
			}
		} else {
			err = nil
		}
		if err != nil {
			configFailures[topic.ID] = &protocol.LifecycleFailure{Category: protocol.FailureConfiguration, Code: "repository_source_unavailable", Message: err.Error(), At: a.now()}
		}
		query.Topics = append(query.Topics, protocol.LifecycleTopicQuery{
			Project:                 project,
			Source:                  source,
			InspectRelayProxy:       state.ArmedRelay.Relay != nil && len(state.ArmedRelay.Leases) > 0,
			TopicID:                 topic.ID,
			Generation:              state.ResourceGeneration,
			Repo:                    repo,
			Dir:                     topic.Dir,
			EffectiveSandboxConfig:  effective,
			ExpectedBootOperationID: expectedBootOperationID,
		})
	}
	if len(query.Topics) == 0 {
		return nil
	}

	err = a.sendLifecycleInventory(ctx, node, query, func(inventory protocol.LifecycleInventory) error {
		// A response from a replaced connection cannot update lifecycle authority.
		for i, report := range inventory.Reports {
			if err := continuation(); err != nil {
				return err
			}
			if failure := configFailures[report.TopicID]; failure != nil {
				report.Evidence, report.Failure, report.Outcome = protocol.LifecycleEvidenceContradictory, failure, protocol.OperationFailed
			}
			inventory.Reports[i] = report
		}
		current, err := a.Nodes.WithConnection(ctx, node, func(ctx context.Context) error {
			// Caller authority: Stop cannot commit inventory evidence.
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("inventory application canceled: %w", err)
			}
			for _, report := range inventory.Reports {
				if err := a.applyReconcile(ctx, report); err != nil {
					return err
				}
				if report.Evidence == protocol.LifecycleEvidenceReady {
					if _, err := a.queueRelayRearm(ctx, report.TopicID, true); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("apply current connection inventory: %w", err)
		}
		if !current {
			return errors.New("lifecycle inventory came from a replaced connection")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read and apply lifecycle inventory: %w", err)
	}
	// Recovered completion can advance ResourceGeneration after the initial
	// query. Confirm checkout metadata for that learned generation before the
	// reconnect gate admits launches; the first query could not know it yet.
	confirmed := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{}}
	for _, topic := range query.Topics {
		state, _, err := a.Store.Lifecycle(ctx, topic.TopicID)
		if err != nil {
			return fmt.Errorf("read recovered environment generation: %w", err)
		}
		if state.ResourceGeneration != topic.Generation {
			topic.Generation = state.ResourceGeneration
			applied, err := a.Store.AppliedSandboxConfig(ctx, topic.TopicID)
			if err != nil {
				return fmt.Errorf("read recovered runtime owner: %w", err)
			}
			// Successful reconciliation may promote a new runtime even if relay
			// maintenance already replaced the retained operation afterwards.
			if applied != nil && applied.ResourceGeneration == state.ResourceGeneration {
				topic.EffectiveSandboxConfig = applied.Stamp
				topic.ExpectedBootOperationID = applied.OperationID
			}
			confirmed.Topics = append(confirmed.Topics, topic)
		}
	}
	if len(confirmed.Topics) != 0 {
		if err := a.sendLifecycleInventory(ctx, node, confirmed, func(answer protocol.LifecycleInventory) error {
			// Confirmation is another network response: a connection replaced while
			// it was in flight no longer owns this topic's lifecycle authority.
			current, err := a.Nodes.WithConnection(ctx, node, func(ctx context.Context) error {
				// Caller authority: Stop cannot commit confirmation evidence.
				if err := ctx.Err(); err != nil {
					return fmt.Errorf("confirmation application canceled: %w", err)
				}
				for _, report := range answer.Reports {
					if err := a.applyReconcile(ctx, report); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return fmt.Errorf("apply current connection confirmation: %w", err)
			}
			if !current {
				return errors.New("lifecycle confirmation came from a replaced connection")
			}
			return nil
		}); err != nil {
			return fmt.Errorf("confirm recovered checkout mapping: %w", err)
		}
	}
	return nil
}

// applyReconcile lands one snapshot on the store. Every verdict the store
// reaches about the evidence itself is settled here and returns nil: the
// node's inventory is built from durable custody, so a report that is stale,
// conflicting or invalid comes back identical on every reconnect, and
// disconnecting over it would loop the tunnel forever. Only a store failure
// is returned — the one case asking again can help.
func (a *API) applyReconcile(ctx context.Context, report protocol.LifecycleReconcileReport) error {
	_, err := a.Store.ApplyLifecycleReconcile(ctx, report.TopicID, lifecycle.Reconcile{
		RelayProxy:         report.RelayProxy,
		RelayLeafExpiresAt: report.RelayLeafExpiresAt,
		SandboxStorage:     report.SandboxStorage,
		Daemon:             report.Daemon,
		Seq:                report.Seq,
		OperationID:        report.OperationID,
		Outcome:            lifecycle.Status(report.Outcome),
		Failure:            failureRecord(report.Failure),
		Retained:           lifecycle.State(report.Retained),
		Digest:             report.Digest,
		Cleanup:            report.Cleanup,
		Evidence:           lifecycle.Evidence(report.Evidence),
		Generation:         report.Generation,
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNoLifecycle):
		// The topic was deleted while its node's snapshot was in flight.
		return nil
	case errors.Is(err, lifecycle.ErrStaleReport):
		// History; the record has already moved past it. Logged, because a
		// topic whose state does not follow its node is diagnosed from here.
		a.log().Warn("ignored a stale reconciliation report",
			"topic", report.TopicID, "operation", report.OperationID, "daemon", report.Daemon,
			"seq", report.Seq, "evidence", report.Evidence, "error", err)
		return nil
	case errors.Is(err, lifecycle.ErrInvalidReport), errors.Is(err, store.ErrReportConflict):
		// A node-side bug: retrying cannot mend malformed evidence or a
		// reused sequence, so it is dropped — loudly — and the operation it
		// answers for fails, so the operator sees an ending rather than an
		// operation nothing will ever finish.
		a.log().Error("a node's reconciliation evidence could not be applied",
			"topic", report.TopicID, "operation", report.OperationID, "error", err)
		if report.OperationID != "" &&
			(report.Outcome == protocol.OperationSucceeded || report.Outcome == protocol.OperationFailed) {
			a.abandonInvalidEvidence(ctx, report.TopicID, report.OperationID, err.Error())
		}
		return nil
	default:
		return fmt.Errorf("apply reconciliation for topic %s: %w", report.TopicID, err)
	}
}

// abandonInvalidEvidence fails the operation a node's unusable terminal
// evidence answered for. Best-effort: the report may name an operation that
// is no longer current, and that is logged rather than returned.
func (a *API) abandonInvalidEvidence(ctx context.Context, topicID, opID, message string) {
	if _, err := a.Store.AbandonLifecycleOperation(ctx, topicID, opID, lifecycle.Failure{
		Category: "infrastructure",
		Code:     "reconcile_evidence_invalid",
		Message:  message,
		At:       store.Stamp(a.now()),
	}); err != nil {
		a.log().Warn("could not fail the operation a node's invalid evidence answered for",
			"topic", topicID, "operation", opID, "error", err)
	}
}
