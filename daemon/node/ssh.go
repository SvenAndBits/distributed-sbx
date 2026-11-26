package node

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/daemon/sshagent"
	"github.com/SvenAndBits/distributed-sbx/protocol"
	"github.com/SvenAndBits/distributed-sbx/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// SSHAuthority is a public-only, authenticated hub control connection.
type SSHAuthority interface {
	SSHContext(context.Context, string, uint64) (sshkeys.TopicState, error)
	ApplySSH(context.Context, string, sshkeys.Binding) (sshkeys.Application, error)
	SSHIdentities(context.Context, string, sshkeys.Binding) ([]sshkeys.Key, error)
	SignSSH(context.Context, string, sshkeys.Binding, string, []byte, agent.SignatureFlags) (*ssh.Signature, error)
}

type sshManager interface {
	ProvisionSSH(context.Context, string, uint64, sshkeys.Snapshot) (vm.SSHUser, error)
	StartSSHAgent(context.Context, string, uint64, vm.SSHAgentConfig) (vm.SSHAgentBridge, error)
}

type topicSSH struct {
	application sshkeys.Application
	preparation *sandboxPrep
	retired     atomic.Bool
	started     chan struct{}
	bridge      vm.SSHAgentBridge // published by started
	startErr    error
}

const (
	sshListRequest       = 11
	sshListResponse      = 12
	sshSignResponse      = 14
	sshStringHeader      = 4
	sshListHeader        = 1 + sshStringHeader
	sshSignatureOverhead = 1 + 3*sshStringHeader
	sshAuthorityTimeout  = 5 * time.Second
)

func (n *Node) UseSSH(authority SSHAuthority) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sshAuthority = authority
}

func (n *Node) sshHeld(identity string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sshBindings[identity] != nil || n.fleetBindings[identity] != nil
}

func (n *Node) startTopicSSH(ctx context.Context, topic string, p *sandboxPrep, reconcile bool) error {
	n.mu.Lock()
	authority := n.sshAuthority
	manager, ok := n.sandbox.(sshManager)
	closed := n.sshClosed
	n.mu.Unlock()
	if closed {
		return errors.New("node SSH service is shutting down")
	}
	// Defend sandbox boot against missing wiring, never infer unsigned settings.
	if authority == nil || !ok {
		return errors.New("sandbox SSH authority/manager is not wired")
	}
	operationID := p.vaultOperationID
	if reconcile {
		var err error
		operationID, err = n.sshReconcileOperation(topic, p.generation)
		if err != nil {
			return err
		}
	}
	state, err := authority.SSHContext(ctx, topic, p.generation)
	if err != nil {
		return fmt.Errorf("read pinned SSH application: %w", err)
	}
	application, err := selectSSHApplication(state, p.generation, operationID, reconcile)
	if err != nil {
		return err
	}
	// Preparation and managed SSH files must use the same pinned boot source.
	if p.repositorySource != nil && (application.Snapshot.Source == nil || *p.repositorySource != *application.Snapshot.Source) {
		return errors.New("repository endpoint changed between preparation and SSH provisioning")
	}
	if p.repositorySource != nil {
		// Caller validation: equal endpoints cannot replace the selected provider,
		// deployment or a verified upstream identity in the pinned SSH application.
		project := application.Snapshot.Project
		if project == nil || project.Provider != p.project.Provider || project.Instance != p.project.Instance || !p.project.SameNamespace(project.Namespace) ||
			p.project.UpstreamID != nil && (project.UpstreamID == nil || *p.project.UpstreamID != *project.UpstreamID) {
			return errors.New("repository identity changed between preparation and SSH provisioning")
		}
	}
	identity := protocol.TopicResourceIdentity(topic, p.generation)
	held := &topicSSH{application: application, preparation: p, started: make(chan struct{})}
	n.mu.Lock()
	if n.sshBindings == nil {
		n.sshBindings = make(map[string]*topicSSH)
	}
	if n.sshBindings[identity] != nil {
		n.mu.Unlock()
		return errors.New("previous SSH bridge has not been retired")
	}
	n.sshBindings[identity] = held
	n.mu.Unlock()
	defer close(held.started)
	validate := func(context.Context) error { return n.validateSSHBinding(topic, identity, held) }
	if err := validate(ctx); err != nil {
		held.startErr = err
		return err
	}
	user, err := manager.ProvisionSSH(ctx, topic, p.generation, application.Snapshot)
	if err != nil {
		held.startErr = err
		return fmt.Errorf("provision SSH configuration: %w", err)
	}
	bridge, err := manager.StartSSHAgent(ctx, topic, p.generation, vm.SSHAgentConfig{
		User: user.UID, RuntimeDir: vm.SSHRuntimeDir,
		Apply: func(ctx context.Context, boot string) error {
			if err := validate(ctx); err != nil {
				return err
			}
			if reconcile && held.application.Binding.BootID != boot {
				return errors.New("applied SSH snapshot belongs to another VM boot; restart the sandbox")
			}
			held.application.Binding.BootID = boot
			applied, err := authority.ApplySSH(ctx, topic, held.application.Binding)
			if err != nil {
				return fmt.Errorf("acknowledge SSH application: %w", err)
			}
			if applied.Binding != held.application.Binding {
				return errors.New("hub acknowledged another SSH binding")
			}
			return validate(ctx)
		}, Validate: validate, Handle: func(ctx context.Context, payload []byte) ([]byte, error) {
			return HandleSSHAgentRequest(ctx, authority, topic, held.application, payload)
		},
	})
	held.bridge, held.startErr = bridge, err
	if err != nil {
		return fmt.Errorf("start SSH agent bridge: %w", err)
	}
	if err := n.prepareGuestFleet(ctx, topic, p, user, held); err != nil {
		return fmt.Errorf("prepare Fleet agent: %w", err)
	}
	go func() {
		<-held.started
		err := bridge.Wait()
		operation := n.topicOperation(topic)
		if err := operation.LockContext(n.lifecycleCtx); err != nil {
			return
		}
		defer operation.Unlock()
		n.mu.Lock()
		current := n.sshBindings[identity] == held && !held.retired.Load() && !n.sshClosed
		n.mu.Unlock()
		if current {
			n.sshNotice(topic, false, fmt.Sprintf("SSH agent bridge ended: %v", err))
		}
	}()
	n.sshNotice(topic, true, "")
	return nil
}

func selectSSHApplication(state sshkeys.TopicState, generation uint64, operation string, reconcile bool) (sshkeys.Application, error) {
	application := state.Pending
	if reconcile {
		application = state.Applied
	}
	if application == nil || application.Binding.OperationID == "" || application.Binding.Epoch == 0 || application.Binding.Epoch != state.Epoch || application.Binding.Generation != generation || application.Binding.Revision != application.Snapshot.Revision {
		return sshkeys.Application{}, errors.New("SSH application is missing or retired; restart the sandbox")
	}
	if operation == "" || application.Binding.OperationID != operation || (!reconcile && application.Binding.BootID != "") {
		return sshkeys.Application{}, errors.New("SSH snapshot belongs to another accepted operation or boot")
	}
	if reconcile && application.Binding.BootID == "" {
		return sshkeys.Application{}, errors.New("applied SSH snapshot has no boot identity; restart the sandbox")
	}
	if err := sshkeys.ValidateSnapshot(application.Snapshot); err != nil {
		return sshkeys.Application{}, fmt.Errorf("invalid pinned SSH snapshot: %w", err)
	}
	return *application, nil
}

func (n *Node) validateSSHBinding(topic, identity string, held *topicSSH) error {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	p := held.preparation
	if n.vaultStopped || n.sshClosed || held.retired.Load() || n.sshBindings[identity] != held || n.prep[topic] != p || (p.status != prepPreparing && p.status != prepReady) {
		return errors.New("SSH VM preparation binding was retired")
	}
	return nil
}

// ReconcileSSH is invoked after a successful hub connection, outside startup.
// It reuses Applied only and never captures current global settings.
func (n *Node) ReconcileSSH(ctx context.Context) {
	if err := n.sshReconcileMu.LockContext(ctx); err != nil {
		return
	}
	defer n.sshReconcileMu.Unlock()
	n.prepMu.Lock()
	ready := make(map[string]*sandboxPrep)
	for topic, p := range n.prep {
		if p.status == prepReady {
			ready[topic] = p
		}
	}
	n.prepMu.Unlock()
	for topic, p := range ready {
		if ctx.Err() != nil {
			return
		}
		func() {
			operation := n.topicOperation(topic)
			if err := operation.LockContext(ctx); err != nil {
				return
			}
			defer operation.Unlock()
			n.prepMu.Lock()
			current := n.prep[topic] == p && p.status == prepReady
			n.prepMu.Unlock()
			if !current {
				return
			}
			if _, err := n.sshReconcileOperation(topic, p.generation); err != nil {
				cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				cleanupErr := n.retireOwnedPreparationSSH(cleanup, topic, p)
				stop()
				n.sshNotice(topic, false, errors.Join(err, cleanupErr).Error())
				return
			}
			identity := protocol.TopicResourceIdentity(topic, p.generation)
			n.mu.Lock()
			held := n.sshBindings[identity]
			n.mu.Unlock()
			if held != nil {
				select {
				case <-held.started:
				default:
					return
				}
				if held.bridge != nil {
					select {
					case <-held.bridge.Done():
					default:
						return
					}
				}
				if err := n.retireSSH(ctx, identity); err != nil {
					n.sshNotice(topic, false, err.Error())
					return
				}
			}
			attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := n.startTopicSSH(attempt, topic, p, true)
			cancel()
			if err != nil {
				n.sshNotice(topic, false, err.Error())
				cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				if cleanupErr := n.retireOwnedPreparationSSH(cleanup, topic, p); cleanupErr != nil {
					n.log().Warn("SSH reconciliation cleanup failed", "topic", topic, "error", cleanupErr)
				}
				stop()
			}
		}()
	}
}

// A ready disk mark describes filesystem preparation, not the outcome of the
// latest boot operation. Relay maintenance preserves that boot; failed or
// interrupted preparation cannot acquire SSH authority from the disk mark.
func (n *Node) sshReconcileOperation(topic string, generation uint64) (string, error) {
	if n.lifecycle == nil {
		return "", errors.New("SSH reconciliation requires local lifecycle custody; restart the sandbox")
	}
	record, found, err := n.lifecycle.store.Read(topic)
	if err != nil {
		return "", fmt.Errorf("read SSH lifecycle custody: %w", err)
	}
	if !found || record.Current != nil && (record.Current.Kind != string(protocol.OperationRearmRelay) || record.Current.Generation != generation) || (record.Deletion != nil && record.Deletion.Generation >= generation) {
		return "", errors.New("SSH preparation is failed, interrupted, or retired; restart the sandbox")
	}
	return appliedBootOperation(record.LastApplied, generation)
}

func (n *Node) retireSSH(ctx context.Context, identity string) error {
	n.mu.Lock()
	held := n.sshBindings[identity]
	n.mu.Unlock()
	if held == nil {
		return n.retireFleet(ctx, identity)
	} // A topic without a Git bridge can still hold Fleet custody.
	return n.retireSSHBinding(ctx, identity, held)
}

func (n *Node) retireSSHBinding(ctx context.Context, identity string, held *topicSSH) error {
	if held == nil {
		return nil
	}
	n.mu.Lock()
	if n.sshBindings[identity] != held {
		n.mu.Unlock()
		return nil
	}
	held.retired.Store(true)
	fleetHeld := n.fleetBindings[identity]
	if fleetHeld != nil && fleetHeld.sshOwner != held {
		fleetHeld = nil
	} // A replacement has its own independent owner.
	n.mu.Unlock()
	fleetErr := n.retireFleetBinding(ctx, identity, fleetHeld)
	select {
	case <-held.started:
	case <-ctx.Done():
		return errors.Join(fleetErr, fmt.Errorf("SSH startup cleanup: %w", ctx.Err()))
	}
	if held.bridge != nil {
		if err := held.bridge.Close(); err != nil {
			var unknown *vm.RemoteCleanupUnknown
			if errors.As(err, &unknown) {
				return errors.Join(fleetErr, fmt.Errorf("SSH helper cleanup: %w", err))
			}
			topic, _, _ := protocol.ParseTopicResourceIdentity(identity)
			// A guest side that was already gone left nothing of the bridge to
			// release; the binding is retired like the Fleet bridge's.
			if vm.OnlyGuestGone(err) {
				n.log().Warn("SSH agent bridge was already closed on the guest side", "topic", topic, "error", err)
			} else {
				// A reported process exit with nonzero status is a service failure,
				// not evidence that the helper still occupies this VM.
				n.log().Warn("SSH helper exited with failure during cleanup", "topic", topic, "identity", identity, "error", err)
			}
		}
	}
	var unknown *vm.RemoteCleanupUnknown
	if errors.As(held.startErr, &unknown) {
		return errors.Join(fleetErr, unknown)
	}
	if fleetErr != nil {
		return fleetErr
	} // Keep combined signing custody until every helper is settled.
	n.mu.Lock()
	if n.sshBindings[identity] == held {
		delete(n.sshBindings, identity)
	}
	n.mu.Unlock()
	return nil
}

func (n *Node) sshNotice(topic string, cleared bool, detail string) {
	n.Notify(protocol.Notice{TopicID: topic, Source: "ssh-agent", Key: "unavailable", Title: "Sandbox SSH agent unavailable", Detail: detail, Cleared: cleared})
}

// sshVMReplaced settles helper custody after a disk-preserving VM replacement.
// The captured binding, not just its reusable topic/generation, identifies the
// cleanup: a delayed callback must never retire a replacement's SSH bridge.
func (n *Node) sshVMReplaced(identity string, held *topicSSH) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if held != nil && n.sshBindings[identity] == held {
		held.retired.Store(true)
		delete(n.sshBindings, identity)
		if fleetHeld := n.fleetBindings[identity]; fleetHeld != nil && fleetHeld.sshOwner == held {
			fleetHeld.retired.Store(true)
			delete(n.fleetBindings, identity)
		}
	}
}

func (n *Node) invalidatePreparationSSH(topic string, p *sandboxPrep) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if held := n.sshBindings[protocol.TopicResourceIdentity(topic, p.generation)]; held != nil && held.preparation == p {
		held.retired.Store(true)
	}
}

func (n *Node) finishSSHPreparation(ctx context.Context, topic string, p *sandboxPrep) {
	identity := protocol.TopicResourceIdentity(topic, p.generation)
	n.prepMu.Lock()
	ready := n.prep[topic] == p && p.status == prepReady && ctx.Err() == nil
	n.prepMu.Unlock()
	n.mu.Lock()
	held := n.sshBindings[identity]
	owns := held != nil && held.preparation == p
	n.mu.Unlock()
	if !owns || (ready && !held.retired.Load()) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := n.retireSSHBinding(ctx, identity, held); err != nil {
		n.sshNotice(topic, false, err.Error())
	}
}

func (n *Node) retireOwnedPreparationSSH(ctx context.Context, topic string, p *sandboxPrep) error {
	identity := protocol.TopicResourceIdentity(topic, p.generation)
	n.mu.Lock()
	held := n.sshBindings[identity]
	owns := held != nil && held.preparation == p
	n.mu.Unlock()
	if !owns {
		return nil
	}
	return n.retireSSHBinding(ctx, identity, held)
}

func (n *Node) CloseSSH(ctx context.Context) error {
	n.mu.Lock()
	n.sshClosed = true
	identities := make([]string, 0, len(n.sshBindings))
	for id, held := range n.sshBindings {
		held.retired.Store(true)
		identities = append(identities, id)
	}
	for id, held := range n.fleetBindings {
		held.retired.Store(true)
		// Git and Fleet share one signing-manifest identity; retire it once.
		if _, shared := n.sshBindings[id]; !shared {
			identities = append(identities, id)
		}
	}
	n.mu.Unlock()
	var result error
	for _, id := range identities {
		result = errors.Join(result, n.retireSSH(ctx, id))
	}
	return result
}

// A confirmed deletion of every named VM is stronger helper-exit evidence than
// an interrupted exec stream. Keep this accounting under the existing Signing
// manifest category so in-flight deletion manifests keep their exact identities.
func (n *Node) sshVMsRemoved(resources protocol.TopicResources) bool {
	vms := make(map[string]bool, len(resources.VMs))
	for _, id := range resources.VMs {
		vms[id] = true
	}
	for _, id := range resources.Signing {
		topic, generation, ok := protocol.ParseTopicResourceIdentity(id)
		if !ok || !vms[protocol.SandboxResourceIdentity(topic, generation)] {
			return false
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, id := range resources.Signing {
		if held := n.sshBindings[id]; held != nil {
			held.retired.Store(true)
			delete(n.sshBindings, id)
		}
		if held := n.fleetBindings[id]; held != nil {
			held.retired.Store(true)
			delete(n.fleetBindings, id)
		}
	}
	return true
}

// HandleSSHAgentRequest is the standard agent-wire to hub-control conversion.
// The bridge owner validates its local VM binding before and after this call;
// the hub independently authorizes every operation. No private keys enter Node.
func HandleSSHAgentRequest(ctx context.Context, authority SSHAuthority, topic string, application sshkeys.Application, p []byte) ([]byte, error) {
	if !sshagent.ValidRequest(p) {
		return nil, errors.New("only bounded SSH list/sign requests are allowed")
	}
	// Leave transport time to return an agent failure when hub calls time out.
	ctx, cancel := context.WithTimeout(ctx, sshAuthorityTimeout)
	defer cancel()
	if p[0] == sshListRequest {
		keys, err := authority.SSHIdentities(ctx, topic, application.Binding)
		if err != nil {
			return nil, fmt.Errorf("list applied SSH identities: %w", err)
		}
		out := make([]byte, sshListHeader)
		out[0] = sshListResponse
		appliedKeys := make(map[string]sshkeys.Key, len(application.Snapshot.Keys))
		for _, key := range application.Snapshot.Keys {
			appliedKeys[key.ID] = key
		}
		for _, key := range keys {
			if err := sshkeys.ValidateLabel(key.Label); err != nil {
				return nil, fmt.Errorf("invalid SSH identity label: %w", err)
			}
			applied, found := appliedKeys[key.ID]
			if !found {
				return nil, errors.New("SSH key id is absent from snapshot")
			}
			public, err := sshkeys.PublicKey(applied.PublicKey)
			if err != nil {
				return nil, fmt.Errorf("parse applied SSH identity: %w", err)
			}
			live, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey))
			if err != nil || !bytes.Equal(public.Marshal(), live.Marshal()) {
				return nil, errors.New("hub returned an SSH identity outside the applied snapshot")
			}
			blob := public.Marshal()
			if len(out)+len(blob)+len(key.Label)+2*sshStringHeader > sshagent.MaxFrame {
				return nil, errors.New("SSH identity response exceeds frame bound")
			}
			entry := ssh.Marshal(struct {
				Blob    []byte
				Comment string
			}{blob, key.Label})
			out = append(out, entry...)
		}
		binary.BigEndian.PutUint32(out[1:sshListHeader], uint32(len(keys)))
		return out, nil
	}
	var request struct {
		Key, Data []byte
		Flags     uint32
	}
	if err := ssh.Unmarshal(p[1:], &request); err != nil {
		return nil, fmt.Errorf("decode SSH sign request: %w", err)
	}
	for _, key := range application.Snapshot.Keys {
		public, err := sshkeys.PublicKey(key.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("parse applied SSH identity: %w", err)
		}
		if !bytes.Equal(public.Marshal(), request.Key) {
			continue
		}
		signature, err := authority.SignSSH(ctx, topic, application.Binding, key.ID, request.Data, agent.SignatureFlags(request.Flags))
		if err != nil {
			return nil, fmt.Errorf("sign with applied SSH identity: %w", err)
		}
		if signature == nil {
			return nil, errors.New("hub returned no SSH signature")
		}
		algorithm := public.Type()
		if request.Flags == uint32(agent.SignatureFlagRsaSha256) {
			algorithm = ssh.KeyAlgoRSASHA256
		}
		if request.Flags == uint32(agent.SignatureFlagRsaSha512) {
			algorithm = ssh.KeyAlgoRSASHA512
		}
		if signature.Format != algorithm || len(signature.Rest) != 0 || len(signature.Blob)+len(signature.Format)+sshSignatureOverhead > sshagent.MaxFrame {
			return nil, errors.New("hub returned an invalid SSH signature algorithm or size")
		}
		if err := public.Verify(request.Data, signature); err != nil {
			return nil, fmt.Errorf("hub SSH signature does not match requested public identity: %w", err)
		}
		return append([]byte{sshSignResponse}, ssh.Marshal(struct{ Signature []byte }{ssh.Marshal(signature)})...), nil
	}
	return nil, errors.New("SSH key is absent from the applied snapshot")
}
