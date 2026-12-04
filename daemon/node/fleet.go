package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync/atomic"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/fleetagent"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

type FleetAuthority interface {
	fleetagent.Authority
	FleetConfig(context.Context, string, uint64) ([]fleet.Target, error)
}
type fleetManager interface {
	StartFleetAgent(context.Context, string, uint64, vm.SSHUser, func(context.Context) error, func(context.Context, string) error, fleetagent.Open) (vm.FleetAgentBridge, error)
}
type topicFleet struct {
	update   contextMutex
	retired  atomic.Bool
	bridge   vm.FleetAgentBridge
	sshOwner *topicSSH
	validate func(context.Context) error
	open     fleetagent.Open
	started  chan struct{}
	err      error
}

// UseFleet accepts the public-only hub authority.
func (n *Node) UseFleet(authority FleetAuthority) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fleetAuthority = authority
}

func (n *Node) fleetEnabled() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.fleetAuthority != nil }

func (n *Node) newTopicFleet(topic string, generation uint64, validate func(context.Context) error, binding sshkeys.Binding) (*topicFleet, bool, error) {
	identity := protocol.TopicResourceIdentity(topic, generation)
	n.mu.Lock()
	defer n.mu.Unlock()
	// Lifecycle custody: no preparation may publish behind a forget or shutdown snapshot.
	if n.forgetting[topic] || n.sshClosed {
		return nil, false, errors.New("fleet topic binding is being retired")
	}
	if held := n.fleetBindings[identity]; held != nil {
		return held, false, nil
	}
	held := &topicFleet{started: make(chan struct{})}
	if n.fleetBindings == nil {
		n.fleetBindings = make(map[string]*topicFleet)
	}
	n.fleetBindings[identity] = held
	held.validate = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("validate Fleet topic binding: %w", err)
		}
		n.mu.Lock()
		current := n.fleetBindings[identity] == held && !held.retired.Load() && !n.sshClosed
		n.mu.Unlock()
		// Lifecycle custody: a retired listener cannot acquire a replacement's authority.
		if !current {
			return errors.New("fleet topic binding was retired")
		}
		if validate != nil {
			return validate(ctx)
		}
		return nil
	}
	authority := n.fleetAuthority
	held.open = func(ctx context.Context, machine string) (fleetagent.Session, error) {
		if err := held.validate(ctx); err != nil {
			return nil, err
		}
		socket, err := authority.FleetOpen(ctx, topic, generation, binding)
		if err != nil {
			return nil, fmt.Errorf("open Fleet client: %w", err)
		}
		if socket == "" {
			return nil, errors.New("hub returned no Fleet socket identity")
		}
		return &fleetagent.Client{Authority: authority, Socket: socket, Machine: machine, Validate: held.validate}, nil
	}
	return held, true, nil
}

func (n *Node) prepareGuestFleet(ctx context.Context, topic string, p *sandboxPrep, user vm.SSHUser, sshHeld *topicSSH) error {
	if !n.fleetEnabled() {
		return nil
	}
	n.mu.Lock()
	manager, ok := n.sandbox.(fleetManager)
	n.mu.Unlock()
	if !ok {
		return errors.New("fleet sandbox manager is not wired")
	}
	identity := protocol.TopicResourceIdentity(topic, p.generation)
	validate := func(context.Context) error { return n.validateSSHBinding(topic, identity, sshHeld) }
	held, created, err := n.newTopicFleet(topic, p.generation, validate, sshHeld.application.Binding)
	if err != nil {
		return err
	}
	if !created {
		return errors.New("previous Fleet guest binding has not been retired")
	}
	n.mu.Lock()
	held.sshOwner = sshHeld
	n.mu.Unlock()
	defer close(held.started)
	held.bridge, held.err = manager.StartFleetAgent(ctx, topic, p.generation, user, held.validate, func(ctx context.Context, boot string) error {
		if boot != sshHeld.application.Binding.BootID {
			return errors.New("fleet agent belongs to another VM boot")
		}
		return held.validate(ctx)
	}, held.open)
	if held.err != nil {
		return held.err
	}
	n.mu.Lock()
	authority := n.fleetAuthority
	n.mu.Unlock()
	targets, err := authority.FleetConfig(ctx, topic, p.generation)
	if err != nil {
		held.err = err
		return fmt.Errorf("load Fleet guest configuration: %w", err)
	}
	_, held.err = held.bridge.Configure(ctx, targets)
	return held.err
}

// TopicFleetList lists the Fleet targets for a sandbox guest process holding the topic's
// Vault bearer. The bearer alone names the topic and its generation.
func (n *Node) TopicFleetList(ctx context.Context, bearer string) (fleet.Listing, error) {
	caller, err := n.captureVaultCaller(bearer)
	if err != nil {
		return fleet.Listing{}, err
	}
	listing, err := n.fleetListing(ctx, caller.topic, caller.generation)
	if err != nil {
		return fleet.Listing{}, err
	}
	// Caller validation after slow publication: a reset or stopped topic gets no result.
	if err := n.revalidateVaultCaller(caller, nil); err != nil {
		return fleet.Listing{}, err
	}
	return listing, nil
}

// fleetListing obtains the topic generation's current hub-filtered targets and
// publishes their OpenSSH files before returning the entries.
func (n *Node) fleetListing(ctx context.Context, topic string, generation uint64) (fleet.Listing, error) {
	n.mu.Lock()
	held := n.fleetBindings[protocol.TopicResourceIdentity(topic, generation)]
	authority := n.fleetAuthority
	n.mu.Unlock()
	if authority == nil || held == nil {
		return fleet.Listing{}, errors.New("fleet is unavailable for this topic; restart the topic")
	}
	select {
	case <-held.started:
	case <-ctx.Done():
		return fleet.Listing{}, fmt.Errorf("wait for Fleet preparation: %w", ctx.Err())
	}
	if held.err != nil {
		return fleet.Listing{}, held.err
	}
	if err := held.update.LockContext(ctx); err != nil {
		return fleet.Listing{}, fmt.Errorf("wait for Fleet configuration publication: %w", err)
	}
	defer held.update.Unlock()
	if err := held.validate(ctx); err != nil {
		return fleet.Listing{}, err
	}
	targets, err := authority.FleetConfig(ctx, topic, generation)
	if err != nil {
		return fleet.Listing{}, fmt.Errorf("load Fleet configuration from hub: %w", err)
	}
	config, err := held.bridge.Configure(ctx, targets)
	if err != nil {
		return fleet.Listing{}, fmt.Errorf("publish Fleet guest configuration: %w", err)
	}
	if err := held.validate(ctx); err != nil {
		return fleet.Listing{}, err
	}
	listing := fleet.Listing{ConfigPath: config, Machines: make([]fleet.Entry, 0, len(targets))}
	for _, target := range targets {
		listing.Machines = append(listing.Machines, fleet.Entry{ID: target.ID, Name: target.Name, Aliases: slices.Clone(target.Aliases), Description: target.Description, Account: target.Account, Target: fleet.Alias(target.ID)})
	}
	return listing, nil
}

func (n *Node) retireFleet(ctx context.Context, identity string) error {
	n.mu.Lock()
	held := n.fleetBindings[identity]
	n.mu.Unlock()
	return n.retireFleetBinding(ctx, identity, held)
}

func (n *Node) retireFleetBinding(ctx context.Context, identity string, held *topicFleet) error {
	if held == nil {
		return nil
	}
	n.mu.Lock()
	// Lifecycle custody: a delayed old cleanup never retires its replacement.
	if n.fleetBindings[identity] != held {
		n.mu.Unlock()
		return nil
	}
	held.retired.Store(true)
	n.mu.Unlock()
	select {
	case <-held.started:
	case <-ctx.Done():
		return fmt.Errorf("wait for Fleet retirement: %w", ctx.Err())
	}
	if err := held.update.LockContext(ctx); err != nil {
		return fmt.Errorf("wait for Fleet configuration retirement: %w", err)
	}
	defer held.update.Unlock()
	var result error
	if held.bridge != nil {
		if err := held.bridge.Close(); err != nil {
			// A guest side that was already gone left nothing of the bridge to
			// release, and the VM stop that follows ends the guest. Keeping the
			// binding would fail every later Restart, Stop or Delete with this
			// error; the binding is retired and the error logged.
			if vm.OnlyGuestGone(err) {
				topic, _, _ := protocol.ParseTopicResourceIdentity(identity)
				n.log().Warn("Fleet guest bridge was already closed on the guest side", "topic", topic, "error", err)
			} else {
				result = fmt.Errorf("close Fleet guest bridge: %w", err)
			}
		}
	}
	if result == nil {
		n.mu.Lock()
		if n.fleetBindings[identity] == held {
			delete(n.fleetBindings, identity)
		}
		n.mu.Unlock()
	}
	return result
}

func (n *Node) composeFleetNetwork(ctx context.Context, topic string, cfg *sandbox.Config, p *sandboxPrep) bool {
	p.fleetAllow = []string{}
	n.mu.Lock()
	authority := n.fleetAuthority
	n.mu.Unlock()
	if authority == nil {
		return true
	} // Nodes without Fleet have no Fleet egress grants.
	targets, err := authority.FleetConfig(ctx, topic, p.generation)
	if err == nil {
		for _, target := range targets {
			if err = fleet.ValidateEndpoint(target.Host, target.Port); err != nil {
				break
			}
			// Fleet's exact-endpoint validator deliberately accepts IP literals;
			// vault destination validation and project declarations are unchanged.
			p.fleetAllow = append(p.fleetAllow, net.JoinHostPort(target.Host, strconv.Itoa(target.Port)))
		}
	}
	if err != nil {
		n.failPrep(topic, p, fmt.Sprintf("load Fleet egress: %v", err))
		return false
	}
	slices.Sort(p.fleetAllow)
	p.fleetAllow = slices.Compact(p.fleetAllow)
	cfg.Network.Allow = append(cfg.Network.Allow, p.fleetAllow...)
	return true
}
