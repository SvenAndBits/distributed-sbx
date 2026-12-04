package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// SBX-27's injections. A name under `integrations.secrets` is a `secrets.allow`
// value the hub mints by impersonating an approved service account, rather than
// one the operator writes into a source file. "Injection" is what an operator
// reads for it: the configuration keys keep their own names. The guest
// never holds it: the boot registers it like every other project secret, so the
// harness sees the placeholder and the runtime substitutes the live value on
// connections to the hosts `secrets.allow` named.
//
// Minted values are short-lived on purpose — an hour — which is only workable
// because the runtime resolves a secret per connection, so replacing a value on
// a running VM costs nothing in the guest. One node-wide sweep keeps them live,
// the way SBX-17's idle stop keeps one detector for every topic.

const (
	// secretSweepTick is how often the sweep looks. The lifetime is an hour, so
	// a minute's granularity leaves the refresh window many ticks wide.
	secretSweepTick = time.Minute
	// secretRefreshFraction is how much of a minted value's lifetime may remain
	// before it is re-minted. A quarter of an hour of slack is many sweeps and
	// many retries of a hub that is briefly away, and it is the same order as
	// the runtime credentials an agent already renews on demand.
	secretRefreshFraction = 0.25
	// secretRetryAfter is how long a failed pass holds a name back. Long enough
	// that a broken approval costs a handful of upstream calls an hour rather
	// than sixty, short enough that several attempts still fit inside the slack
	// the fraction above leaves.
	secretRetryAfter = 5 * time.Minute
	// secretApprovalTick is how long a topic that holds an injection may go
	// without the hub being asked about its approvals. Renewal alone would ask
	// only when a value nears its end, so a withdrawal — a name deselected, or
	// the GCP auth switch turned off — would sit on the running VM for most of
	// an hour. Withdrawal is the operator's decision and has to be prompt, so
	// one read per minting topic every five minutes buys a bound on it. A topic
	// that holds no injection is never asked: it has nothing to withdraw.
	secretApprovalTick = 5 * time.Minute
	// secretNoticeSource and secretNoticeKey name the one condition a topic's
	// injections can be in: something is wrong with keeping them live. One
	// key, because the operator reads one line per topic and the detail names
	// every secret it is about.
	secretNoticeSource = "minted-secret"
	secretNoticeKey    = "minted-secret"
)

// mintedSecret is one minted value as this preparation last obtained it: the
// grant it came from, and the window it is good for. The value itself is not
// here — it went to the runtime and nowhere else.
type mintedSecret struct {
	grantID   string
	issuedAt  time.Time
	expiresAt time.Time
	// notBefore holds a name back after a failed pass. Minting is a paid call
	// to Google through the hub, and a secret that cannot be minted at all — an
	// IAM binding removed under it — would otherwise be attempted every tick
	// for as long as the topic runs.
	notBefore time.Time
}

// due reports whether less than secretRefreshFraction of this value's lifetime
// is left, and the last failure's backoff has passed. A record without both
// stamps — a preparation restored after a node restart, or a hub that answered
// without an expiry — is due, because a value nobody can date is a value nobody
// can renew in time.
func (m mintedSecret) due(now time.Time) bool {
	if now.Before(m.notBefore) {
		return false
	}
	lifetime := m.expiresAt.Sub(m.issuedAt)
	if lifetime <= 0 {
		return true
	}
	return now.After(m.expiresAt.Add(-time.Duration(float64(lifetime) * secretRefreshFraction)))
}

// waited is this record held back until the backoff passes, keeping whatever
// window it already had. The name goes on being served either way.
func (m mintedSecret) waited(now time.Time) mintedSecret {
	m.notBefore = now.Add(secretRetryAfter)
	return m
}

// MintedSecretWriter is the half of a manager that keeps a running VM's minted
// values current. It is separate from SandboxManager for the reason
// ManagedSandboxStorage is: it exists only where the runtime does, and a node
// built without the sandbox has nothing to modify.
type MintedSecretWriter interface {
	// ReplaceSecretValues rewrites the values behind secrets the boot already
	// registered, leaving placeholders and destinations untouched.
	ReplaceSecretValues(ctx context.Context, topic string, generation uint64, values map[string]string) error
	// RemoveSecrets withdraws named secrets from a topic's running VM.
	RemoveSecrets(ctx context.Context, topic string, generation uint64, names []string) error
	// RegisteredMintedSecrets is the minted names a topic's running VM
	// registered at boot, and whether that boot recorded them at all. False is
	// not an empty set: it is a VM prepared before the node wrote the record,
	// whose registered names are unknown.
	RegisteredMintedSecrets(ctx context.Context, topic string, generation uint64) ([]string, bool, error)
}

// approvedSecretGrants is the topic's current injection approvals by name. A
// topic whose GCP auth integration is off has none — the master switch gates
// what it mints, injections included — and neither has an archived one, whose VM
// is not running. A retired approval is evidence rather than authority.
func approvedSecretGrants(status vault.Status) map[string]vault.Grant {
	grants := map[string]vault.Grant{}
	if !status.Enabled || status.Archived {
		return grants
	}
	for _, grant := range status.Grants {
		if grant.Kind == vault.SecretGrant && !grant.Retired && grant.Name != "" {
			grants[grant.Name] = grant
		}
	}
	return grants
}

// selectInjections narrows the config to the injections this topic is approved
// for, before anything reads `secrets.allow`. A declared name nobody selected
// is not a failure and not a placeholder: it leaves the document, exactly as
// though the project had not declared it, so the boot registers nothing for it,
// no variable is set in the guest, its hosts open no egress and it claims no
// harness login. Selecting one later needs a topic Restart — the runtime serves
// only what the boot registered.
//
// It runs before LoadSecrets, which is the whole point of its position: a name
// still in `secrets.allow` with no value and no minting is a preparation
// failure about a source file the operator was never going to write.
func (n *Node) selectInjections(
	ctx context.Context, topicID string, cfg *sandbox.Config, catalog *sandbox.Catalog, preparation *sandboxPrep,
) (map[string]vault.Grant, uint64, bool) {
	declared := cfg.MintedSecrets()
	if len(declared) == 0 {
		return map[string]vault.Grant{}, 0, true
	}
	n.mu.Lock()
	fetch, mint := n.vaultProfiles, n.vaultSecret
	n.mu.Unlock()
	if fetch == nil || mint == nil {
		// Defend the operator: this project's injections come from a hub, and
		// an unenrolled node has none to ask. Not the same case as an
		// unselected one — there is no selection to read at all.
		n.failPrep(topicID, preparation, fmt.Sprintf(
			"%s are injections minted by the hub, and this node is not enrolled with one",
			strings.Join(declared, ", "),
		))
		return nil, 0, false
	}
	status, err := fetch(ctx, topicID)
	if err != nil {
		n.failPrep(topicID, preparation, "could not read the approved injections from the hub")
		return nil, 0, false
	}
	approved := approvedSecretGrants(status)
	selected := make([]string, 0, len(declared))
	for _, name := range declared {
		if _, ok := approved[name]; ok {
			selected = append(selected, name)
		}
	}
	cfg.KeepMintedSecrets(selected, catalog)
	return approved, status.AccessEpoch, true
}

// registeredInjectionRead bounds the one node-local call this narrowing makes.
// It asks the runtime on this machine what a reattached VM's boot recorded, and
// a runtime that will not answer must not hold a terminal open request.
const registeredInjectionRead = 10 * time.Second

// registeredInjections is the injections a topic's VM actually holds: the names
// its boot registered, less anything a sweep has since taken off it.
//
// It is a node-side fact on purpose. The hub's current approvals are a
// different question and the wrong one — a name approved after the boot has no
// value in the running VM, so a terminal must not be handed a placeholder for
// it — and asking the hub would make opening a terminal fail whenever the hub
// is away.
//
// declared is what the project's config names, and it is the answer in the two
// cases where this node knows nothing better: no preparation of its own for
// this topic, and a VM prepared before the node recorded what it registered.
// The second is not a guess — a boot from before the record registered every
// declared name, which is exactly what those VMs hold.
func (n *Node) registeredInjections(topicID string, declared []string) ([]string, error) {
	n.prepMu.Lock()
	preparation, held := n.prep[topicID]
	var names []string
	var read bool
	var generation uint64
	if held {
		read, generation = preparation.mintedRead, preparation.generation
		for name := range preparation.mintedSecrets {
			names = append(names, name)
		}
	}
	n.prepMu.Unlock()
	if !held {
		return declared, nil
	}
	if read {
		slices.Sort(names)
		return names, nil
	}

	// A preparation restored after a node restart holds no record, so the boot
	// itself is asked: the names are on the sandbox this node re-attached to.
	manager, _, _, _, _, _, _ := n.sandboxManager()
	writer, ok := manager.(MintedSecretWriter)
	if !ok { // A node built without the sandbox has no VM to have registered anything.
		return declared, nil
	}
	// Deliberately this node's own context and not the caller's: the read is
	// local to this machine and bounded above, rather than carrying a deadline
	// meant for something else.
	//nolint:contextcheck // node-local and bounded; see the comment above.
	ctx, cancel := context.WithTimeout(context.Background(), registeredInjectionRead)
	defer cancel()
	registered, recorded, err := writer.RegisteredMintedSecrets(ctx, topicID, generation)
	if err != nil {
		return nil, errors.New("could not read which injections this topic's VM registered")
	}
	if !recorded {
		return declared, nil
	}
	return registered, nil
}

// mintSelectedSecrets fills in the values the checkout does not hold, before
// the boot registers anything. Every name left in the config here is one the
// operator selected, and every one of them must mint: a VM booted with an empty
// value behind a placeholder fails at the first request that used it, somewhere
// far from the cause.
func (n *Node) mintSelectedSecrets(
	ctx context.Context, topicID string, cfg *sandbox.Config, values map[string]string,
	approved map[string]vault.Grant, epoch uint64, preparation *sandboxPrep,
) bool {
	selected := cfg.MintedSecrets()
	if len(selected) == 0 {
		n.rememberMintedSecrets(topicID, preparation, map[string]mintedSecret{}, time.Now())
		return true
	}
	n.mu.Lock()
	mint := n.vaultSecret
	n.mu.Unlock()
	if mint == nil { // selectInjections already refused an unwired node.
		n.failPrep(topicID, preparation, "this node cannot mint an injection without a hub")
		return false
	}
	issued := make(map[string]mintedSecret, len(selected))
	for _, name := range selected {
		grant := approved[name]
		token, err := mint(ctx, topicID, grant.ID, epoch)
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			n.failPrep(topicID, preparation, fmt.Sprintf("%s could not be minted: %v", name, err))
			return false
		}
		if token.AccessToken == "" {
			n.failPrep(topicID, preparation, fmt.Sprintf("the hub minted an empty value for %s", name))
			return false
		}
		values[name] = token.AccessToken
		issued[name] = mintedSecret{grantID: grant.ID, issuedAt: time.Now(), expiresAt: token.ExpiresAt}
	}
	n.rememberMintedSecrets(topicID, preparation, issued, time.Now())
	return true
}

// rememberMintedSecrets replaces this preparation's rotation bookkeeping. A
// preparation that has been superseded keeps nothing: the newer one owns the VM
// and minted its own values.
func (n *Node) rememberMintedSecrets(topicID string, preparation *sandboxPrep, issued map[string]mintedSecret, now time.Time) {
	applied := func() bool {
		n.prepMu.Lock()
		defer n.prepMu.Unlock()
		if n.prep[topicID] != preparation {
			return false
		}
		preparation.mintedSecrets = issued
		preparation.mintedRead = true
		preparation.mintedCheckedAt = now
		preparation.mintedWithdrawn = nil
		return true
	}()
	if !applied {
		return
	}
	// Whatever a standing notice said is about a VM this preparation replaced:
	// the secrets it registered are the current approvals, so the condition it
	// named has stopped holding. Notified outside prepMu, which the hub-facing
	// callback must not be taken under.
	n.mintedSecretNotice(topicID, nil, nil)
}

// StartSandboxSecretRotation runs the minted-secret sweep until ctx ends.
func (n *Node) StartSandboxSecretRotation(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(secretSweepTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n.SweepMintedSecrets(ctx, time.Now())
			}
		}
	}()
}

// SweepMintedSecrets is one pass, with the clock injected so a test never
// sleeps. It asks the hub about a topic only when there is something to decide:
// a preparation whose approvals have never been read, or one holding a value
// whose lifetime is nearly spent.
func (n *Node) SweepMintedSecrets(ctx context.Context, now time.Time) {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	writer, ok := manager.(MintedSecretWriter)
	// Defend the runtime: a node built without the sandbox has no VM to modify,
	// and no topic of its own runs injections.
	if !ok {
		return
	}
	for _, topic := range n.mintedSecretTopics(now) {
		if ctx.Err() != nil {
			return
		}
		operation := n.topicOperation(topic)
		operation.Lock()
		func() {
			defer operation.Unlock()
			n.rotateMintedSecrets(ctx, writer, topic, now)
		}()
	}
}

// mintedSecretTopics is the topics worth asking the hub about this tick.
func (n *Node) mintedSecretTopics(now time.Time) []string {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()

	topics := []string{}
	for topic, preparation := range n.prep {
		// Only a ready VM serves a secret. A preparing topic is minting its own
		// values right now, and a failed, stopping or archived one runs nothing.
		if preparation.status != prepReady {
			continue
		}
		if !preparation.mintedRead {
			if now.Before(preparation.mintedRetryAfter) {
				continue
			}
			topics = append(topics, topic)
			continue
		}
		if len(preparation.mintedSecrets) == 0 {
			continue
		}
		// Either a value is running out, or the approvals behind what this VM
		// holds have not been read for a while and a withdrawal could be
		// waiting in them.
		if now.Sub(preparation.mintedCheckedAt) >= secretApprovalTick {
			topics = append(topics, topic)
			continue
		}
		for _, held := range preparation.mintedSecrets {
			if held.due(now) {
				topics = append(topics, topic)
				break
			}
		}
	}
	slices.Sort(topics)
	return topics
}

// rotateMintedSecrets is one topic's pass, under its operation lock.
//
// Two outcomes, and they are deliberately different. A withdrawn approval is
// the operator's decision and takes effect now: the secret leaves the running
// VM. Anything else — a hub that is away, a Google connection that needs
// reauthorizing, an upstream refusal — leaves the value that is already serving
// in place until it expires on its own, and says so in a topic notice. Failing
// the topic over a transient upstream would stop work that is running fine.
func (n *Node) rotateMintedSecrets(ctx context.Context, writer MintedSecretWriter, topic string, now time.Time) {
	preparation, generation, held, read, ok := n.mintedSecretClaim(topic)
	if !ok {
		return
	}
	n.mu.Lock()
	fetch, mint := n.vaultProfiles, n.vaultSecret
	n.mu.Unlock()
	// Defend the caller: a node that lost its hub between the sweep's pass and
	// this one has nothing to mint from. The values it registered go on being
	// served until they expire, which is what the hub-away case does anyway.
	if fetch == nil || mint == nil {
		return
	}
	status, err := fetch(ctx, topic)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Held back for the same reason a failed mint is: a hub that is away is
		// away for minutes, and a notice re-sent every tick says nothing new.
		// Only when the registered set is known — a preparation restored after
		// a node restart has to keep asking, because the hub's approvals are
		// the only place its names survive.
		if read {
			waited := make(map[string]mintedSecret, len(held))
			for name, record := range held {
				waited[name] = record.waited(now)
			}
			n.recordMintedRotation(topic, preparation, waited, nil, now)
		} else {
			n.holdMintedSweep(topic, preparation, now)
		}
		n.mintedSecretNotice(topic, []string{"Could not read this topic's approvals from the hub."}, held)
		return
	}
	approved := approvedSecretGrants(status)

	// The names this VM registered, which is the only set that may be rotated.
	// The runtime replaces a registered secret's value and refuses to add one
	// it has no destinations for, so a name that was approved after the boot
	// would take the whole modification down with it — and it is not live in
	// the guest either way, which is why an injection added to a running topic
	// needs a restart. An approval the project has stopped declaring is
	// the same case in reverse: it is not on this VM, so there is nothing to
	// mint for and nothing to say.
	//
	// A preparation restored after a node restart holds no records, so the boot
	// itself is asked: the names are on the sandbox the node re-attached to.
	registered := held
	if !read {
		names, recorded, err := writer.RegisteredMintedSecrets(ctx, topic, generation)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// Held back like a hub that is away: the runtime is not going to
			// answer differently within the minute, and a notice re-sent every
			// tick says nothing new.
			n.holdMintedSweep(topic, preparation, now)
			n.mintedSecretNotice(topic,
				[]string{"Could not read which injections this topic's VM registered."}, nil)
			return
		}
		registered = map[string]mintedSecret{}
		for _, name := range names {
			registered[name] = mintedSecret{}
		}
		if !recorded {
			// A VM prepared before the node recorded what it registered. What
			// it holds cannot be known and must not be guessed, so nothing is
			// minted here. Nothing is said either: this preparation has no
			// checkout, so the project's declaration is out of reach, and an
			// approval the project stopped declaring would otherwise be told to
			// the operator as work they have to do. The upgrade note carries
			// the one restart.
			n.recordMintedRotation(topic, preparation, map[string]mintedSecret{}, nil, now)
			n.mintedSecretNotice(topic, nil, nil)
			return
		}
	}

	values := map[string]string{}
	issued := map[string]mintedSecret{}
	var withdrawn, problems []string
	for _, name := range slices.Sorted(maps.Keys(registered)) {
		record := registered[name]
		grant, current := approved[name]
		if !current {
			withdrawn = append(withdrawn, name)
			continue
		}
		if !record.due(now) {
			issued[name] = record
			continue
		}
		token, err := mint(ctx, topic, grant.ID, status.AccessEpoch)
		switch {
		case err == nil && token.AccessToken == "":
			issued[name] = record.waited(now)
			problems = append(problems, fmt.Sprintf("%s: the hub minted an empty value.", name))
		case err == nil:
			values[name] = token.AccessToken
			issued[name] = mintedSecret{grantID: grant.ID, issuedAt: now, expiresAt: token.ExpiresAt}
		case errors.Is(err, vault.ErrSecretWithdrawn):
			withdrawn = append(withdrawn, name)
		case ctx.Err() != nil:
			return
		default:
			issued[name] = record.waited(now)
			problems = append(problems, fmt.Sprintf("%s: %v.", name, err))
		}
	}

	// One modification per name rather than one for all of them. The runtime
	// refuses a name it does not already hold, and a refusal fails the whole
	// modification it is in — so a restored preparation, whose registered set
	// is the topic's approvals rather than a record of the boot, cannot lose
	// every other secret's renewal to one name approved after that boot.
	renewed := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if err := writer.ReplaceSecretValues(ctx, topic, generation, map[string]string{name: values[name]}); err != nil {
			if ctx.Err() != nil {
				return
			}
			// It did not land, so the record must not say it did.
			issued[name] = registered[name].waited(now)
			problems = append(problems, fmt.Sprintf("Could not renew %s on the running VM: %v.", name, err))
			continue
		}
		renewed[name] = values[name]
	}
	values = renewed
	removed := withdrawn
	if err := writer.RemoveSecrets(ctx, topic, generation, withdrawn); err != nil {
		if ctx.Err() != nil {
			return
		}
		// Still approved as far as this VM is concerned: the next sweep tries
		// the removal again rather than forgetting the secret is still served.
		for _, name := range withdrawn {
			issued[name] = registered[name].waited(now)
		}
		problems = append(problems, fmt.Sprintf("Could not withdraw %s from the running VM: %v.",
			strings.Join(withdrawn, ", "), err))
		removed = nil
	}

	lines := n.recordMintedRotation(topic, preparation, issued, removed, now)
	n.mintedSecretNotice(topic, append(lines, problems...), issued)
	if len(values) > 0 {
		n.log().Info("injections renewed on a running sandbox",
			"topic", topic, "names", strings.Join(slices.Sorted(maps.Keys(values)), ", "))
	}
}

// holdMintedSweep keeps a preparation whose registered names could not be read
// out of the sweep until the backoff passes. It is the mintedRead half of the
// per-name waited(): a preparation with no records has nothing to stamp.
func (n *Node) holdMintedSweep(topic string, preparation *sandboxPrep, now time.Time) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if n.prep[topic] != preparation {
		return
	}
	preparation.mintedRetryAfter = now.Add(secretRetryAfter)
}

// mintedSecretClaim re-reads the preparation under prepMu and copies what the
// sweep works from, so the hub calls below hold no lifecycle lock.
func (n *Node) mintedSecretClaim(topic string) (*sandboxPrep, uint64, map[string]mintedSecret, bool, bool) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	preparation, held := n.prep[topic]
	if !held || preparation.status != prepReady {
		return nil, 0, nil, false, false
	}
	return preparation, preparation.generation,
		maps.Clone(preparation.mintedSecrets), preparation.mintedRead, true
}

// recordMintedRotation publishes what this pass achieved and answers with the
// operator-facing lines about secrets this VM no longer serves.
func (n *Node) recordMintedRotation(
	topic string, preparation *sandboxPrep, issued map[string]mintedSecret, removed []string, now time.Time,
) []string {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if n.prep[topic] != preparation {
		return nil
	}
	preparation.mintedSecrets = issued
	preparation.mintedRead = true
	preparation.mintedCheckedAt = now
	for _, name := range removed {
		if !slices.Contains(preparation.mintedWithdrawn, name) {
			preparation.mintedWithdrawn = append(preparation.mintedWithdrawn, name)
		}
	}
	slices.Sort(preparation.mintedWithdrawn)
	lines := make([]string, 0, len(preparation.mintedWithdrawn))
	for _, name := range preparation.mintedWithdrawn {
		lines = append(lines, fmt.Sprintf(
			"%s is no longer approved and was removed from this topic's VM; restart the topic after approving it again.", name,
		))
	}
	return lines
}

// mintedSecretNotice raises one notice per topic, or clears it when this pass
// found nothing to say. held is what the topic still serves, so the title can
// name when the oldest value runs out if nothing renews it.
func (n *Node) mintedSecretNotice(topic string, lines []string, held map[string]mintedSecret) {
	if !n.markMintedNotice(topic, len(lines) > 0) {
		return
	}
	if len(lines) == 0 {
		n.Notify(protocol.Notice{
			TopicID: topic, Source: secretNoticeSource, Key: secretNoticeKey, Cleared: true,
		})
		return
	}
	detail := strings.Join(lines[1:], " ")
	if soonest, ok := earliestSecretExpiry(held); ok {
		detail = strings.TrimSpace(detail + " The values this topic holds serve until " +
			soonest.UTC().Format(time.RFC3339) + ".")
	}
	n.Notify(protocol.Notice{
		TopicID: topic, Source: secretNoticeSource, Key: secretNoticeKey,
		Title: lines[0], Detail: detail,
	})
}

// markMintedNotice records whether this topic's minted-secret notice stands and
// answers whether there is anything to say. Clearing a notice nobody raised
// says nothing, and a topic that never mints reaches the operator's notice
// stream not at all.
func (n *Node) markMintedNotice(topic string, raised bool) bool {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()
	if n.mintedNotices == nil {
		n.mintedNotices = map[string]bool{}
	}
	// Topics that left the prep map — deleted, reset — take their bookkeeping
	// with them, the way the idle sweep's stamps do.
	for known := range n.mintedNotices {
		if _, held := n.prep[known]; !held {
			delete(n.mintedNotices, known)
		}
	}
	if !raised && !n.mintedNotices[topic] {
		return false
	}
	n.mintedNotices[topic] = raised
	return true
}

func earliestSecretExpiry(held map[string]mintedSecret) (time.Time, bool) {
	var soonest time.Time
	for _, record := range held {
		if record.expiresAt.IsZero() {
			continue
		}
		if soonest.IsZero() || record.expiresAt.Before(soonest) {
			soonest = record.expiresAt
		}
	}
	return soonest, !soonest.IsZero()
}
