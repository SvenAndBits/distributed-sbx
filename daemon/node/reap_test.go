package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// reapNode is a sandbox-capable node holding whatever the machine holds, with
// the hub's claim wired to answer that `surviving` still exist — or to fail,
// when `err` is set, which is the whole of "the hub could not be asked".
//
// The claim is asked about the ids the reap found, so a test says which of
// them the hub still has rather than what it thinks this node owns.
func reapNode(
	t *testing.T, fake *recordingSandbox, surviving []string, err error,
) *node.Node {
	t.Helper()

	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxClaims(func(_ context.Context, asked []string) ([]string, error) {
		if err != nil {
			return nil, err
		}

		alive := []string{}
		for _, id := range asked {
			if slices.Contains(surviving, id) {
				alive = append(alive, id)
			}
		}

		return alive, nil
	})

	return n
}

// held is one topic's resources as the machine holds them: a running VM.
func held(topic string) vm.TopicResources {
	return vm.TopicResources{Topic: topic, Generation: 1, Sandbox: protocol.SandboxResourceIdentity(topic, 1)}
}

// archived is a topic whose disk is only a snapshot — the idle-stopped topic
// of SBX-16 and SBX-17, which has no VM and is not garbage.
func archived(topic string) vm.TopicResources {
	return vm.TopicResources{Topic: topic, Generation: 1, Snapshot: protocol.SandboxResourceIdentity(topic, 1)}
}

// TestStartupReapKeepsWhatTheHubClaims is the first boundary and the one that
// matters most: the hub still has these topics, so their VMs are the
// operator's live work and startup does not touch them. The archived one is
// the case that looks most like garbage and is not — no VM, only a snapshot,
// which is exactly where an idle-stopped topic's work lives.
//
// It runs the reap where the node really runs it, after reconciliation, so the
// archived topic arrives in the state SBX-16 restores it from rather than in a
// state only this test would produce. The snapshot surviving is the whole of
// that promise: reap it and the next attachment boots a fresh disk over the
// operator's work.
func TestStartupReapKeepsWhatTheHubClaims(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_running"), archived("tpc_idle")}
	fake.reconcileTopics = []string{"tpc_running"}
	fake.reconcileArchived = []string{"tpc_idle"}
	fake.markReady("tpc_running", 1)
	n := reapNode(t, fake, []string{"tpc_running", "tpc_idle"}, nil)
	preparedMarks(t, n, "tpc_running", "tpc_idle")

	if err := n.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	if preparation, ok := n.TopicPreparation("tpc_idle"); !ok || preparation.Status != "archived" {
		t.Fatalf("the idle topic came back %+v, %v; want archived, or this test proves nothing", preparation, ok)
	}

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}

	if len(reap.Reaped) != 0 {
		t.Fatalf("reaped %v, want nothing: the hub claims both", reap.Reaped)
	}
	if len(reap.Kept) != 2 {
		t.Fatalf("kept %v, want both topics", reap.Kept)
	}
	if reap.Undecided != "" {
		t.Fatalf("the reap was undecided (%q) with an answer in hand", reap.Undecided)
	}
	assertQuiet(t, fake.deletes)

	// The archived topic is still archived, and still restorable. A reap that
	// dropped the entry would leave the node with a snapshot it no longer
	// knows to restore from.
	if preparation, ok := n.TopicPreparation("tpc_idle"); !ok || preparation.Status != "archived" {
		t.Fatalf("the idle topic reads %+v, %v after the reap; want it still archived", preparation, ok)
	}
	if preparation, ok := n.TopicPreparation("tpc_running"); !ok || preparation.Status != "ready" {
		t.Fatalf("the running topic reads %+v, %v after the reap; want it still ready", preparation, ok)
	}
}

// TestStartupReapEnumeratesTheMachineBeforeAskingTheHub pins the ordering the
// whole race argument rests on. A topic's hub row exists before its VM does,
// so a listing taken before the question is strictly older than the answer,
// and a topic missing from the answer is one that was forgotten rather than
// one created since. Ask first and that window deletes a topic minutes old.
func TestStartupReapEnumeratesTheMachineBeforeAskingTheHub(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	order := []string{}
	record := func(what string) {
		mu.Lock()
		order = append(order, what)
		mu.Unlock()
	}

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_kept")}
	fake.onInventory = func() { record("enumerated the machine") }

	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxClaims(func(_ context.Context, asked []string) ([]string, error) {
		record("asked the hub")

		// The question carries what the listing found, which is only possible
		// if the listing happened first.
		if !slices.Equal(asked, []string{"tpc_kept"}) {
			t.Errorf("the hub was asked about %v, want the topics just enumerated", asked)
		}

		return asked, nil
	})

	if _, err := n.ReapUnclaimedSandboxes(t.Context()); err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"enumerated the machine", "asked the hub"}
	if !slices.Equal(order, want) {
		t.Fatalf("the reap went %v, want %v", order, want)
	}
}

// The reap can meet command-driven preparation because it waits for the tunnel
// while the API is already serving. It cancels and removes that environment;
// no terminal command is coupled to the long-running work.
func TestStartupReapCancelsPreparationOnAReapedTopic(t *testing.T) {
	fake := newRecordingSandbox()
	fake.prepareStarted = make(chan struct{})
	fake.releasePrepare = make(chan struct{})
	releasePrepare := sync.OnceFunc(func() { close(fake.releasePrepare) })
	fake.inventory = []vm.TopicResources{held("tpc_deleted_mid_preparation")}
	n := reapNode(t, fake, []string{}, nil)
	t.Cleanup(releasePrepare)

	checkout := sandboxedCheckout(t)
	acceptSandboxPreparation(t, n, "tpc_deleted_mid_preparation", checkout)
	<-fake.prepareStarted

	// The operator deleted this topic at the hub while its VM was being built,
	// and the node's own answer to that errand did not arrive. The reap is
	// where the node finds out.
	if _, err := n.ReapUnclaimedSandboxes(t.Context()); err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}

	if _, err := n.OpenTerminal(protocol.TerminalOpenCommand{
		TopicID: "tpc_deleted_mid_preparation", Shells: shellsOf("/bin/sh", "-l"),
	}); err == nil {
		t.Fatal("a terminal opened after its topic environment was reaped")
	}
	releasePrepare()
	if _, ok := n.TopicPreparation("tpc_deleted_mid_preparation"); ok {
		t.Fatal("the reaped topic kept its preparation")
	}
	select {
	case call := <-fake.guest:
		t.Fatalf("a reaped topic's terminal still tried to start in the guest: %+v", call)
	default:
	}
}

// TestStartupReapRemovesWhatNoTopicClaims is the other boundary: the hub was
// asked, it answered, and this topic is not in the answer — it was deleted
// while this node was away, and its VM and snapshot are what nothing will ever
// remove otherwise. The topic the hub does claim, in the same sweep, is proof
// the reap is selective rather than a machine wipe.
func TestStartupReapRemovesWhatNoTopicClaims(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_forgotten"), held("tpc_kept")}
	fake.markReady("tpc_forgotten", 1)
	fake.markReady("tpc_kept", 1)
	n := reapNode(t, fake, []string{"tpc_kept"}, nil)
	marks := preparedMarks(t, n, "tpc_forgotten", "tpc_kept")

	// The node comes back holding both, as reconciliation leaves it — so what
	// the assertions below are about is the reap, not an empty node.
	fake.reconcileTopics = []string{"tpc_forgotten", "tpc_kept"}
	if err := n.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	if _, ok := n.TopicPreparation("tpc_forgotten"); !ok {
		t.Fatal("the topic to be reaped has no preparation entry: the test would prove nothing")
	}

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}

	if len(reap.Reaped) != 1 || reap.Reaped[0] != "tpc_forgotten" {
		t.Fatalf("reaped %v, want only tpc_forgotten", reap.Reaped)
	}
	if len(reap.Kept) != 1 || reap.Kept[0] != "tpc_kept" {
		t.Fatalf("kept %v, want only tpc_kept", reap.Kept)
	}
	if got := awaitCall(t, fake.deletes); got != "tpc_forgotten" {
		t.Fatalf("deleted %q, want tpc_forgotten", got)
	}
	assertQuiet(t, fake.deletes)

	// The node stops holding the topic too. A reap that removed the VM and
	// left the entry would leave this node calling a topic's sandbox ready
	// with no VM behind it.
	if got, ok := n.TopicPreparation("tpc_forgotten"); ok {
		t.Fatalf("the reaped topic still has a preparation: %+v", got)
	}
	if marked, err := marks.Prepared(protocol.TopicResourceIdentity("tpc_forgotten", 1)); err != nil || marked {
		t.Fatalf("the reaped topic's prepared mark reads %v, %v; want it cleared", marked, err)
	}
	if marked, err := marks.Prepared(protocol.TopicResourceIdentity("tpc_kept", 1)); err != nil || !marked {
		t.Fatalf("the kept topic's mark reads %v, %v; want it standing", marked, err)
	}
	if _, ok := n.TopicPreparation("tpc_kept"); !ok {
		t.Fatal("the kept topic lost its preparation entry")
	}
}

// TestStartupReapRemovesAForgottenTopicsSnapshot is the resource the feature
// exists for. A topic idle-stopped into a snapshot and then deleted at the hub
// leaves no VM at all — the topic's own delete never ran, its next create
// never comes, and nothing on this machine but `distributed-node reset` would
// ever take the disk it left. Reaped by the same rule as any other, and the
// archived preparation reconciliation restored for it goes with it.
func TestStartupReapRemovesAForgottenTopicsSnapshot(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{archived("tpc_idle_and_gone")}
	fake.reconcileArchived = []string{"tpc_idle_and_gone"}
	n := reapNode(t, fake, []string{}, nil)
	preparedMarks(t, n, "tpc_idle_and_gone")

	if err := n.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	if preparation, ok := n.TopicPreparation("tpc_idle_and_gone"); !ok || preparation.Status != "archived" {
		t.Fatalf("the topic came back %+v, %v; want archived, or the reap is judging something else", preparation, ok)
	}

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}

	if len(reap.Reaped) != 1 || reap.Reaped[0] != "tpc_idle_and_gone" {
		t.Fatalf("reaped %v, want the forgotten snapshot's topic", reap.Reaped)
	}
	if got := awaitCall(t, fake.deletes); got != "tpc_idle_and_gone" {
		t.Fatalf("deleted %q, want tpc_idle_and_gone", got)
	}
	if got, ok := n.TopicPreparation("tpc_idle_and_gone"); ok {
		t.Fatalf("the reaped topic still offers a restore: %+v", got)
	}
}

// TestStartupReapNamesWhatItCouldNotRemove is the reason the cleanup answers
// with an error at all. A runtime that refuses a delete leaves the resources
// exactly where they were, and an operator whose machine is filling up needs
// them named — counting a refused delete as reaped would report a machine
// clean while it is not. The topic the hub still claims goes on being kept in
// the same sweep: one failure is not a reason to abandon the rest.
func TestStartupReapNamesWhatItCouldNotRemove(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_stuck"), held("tpc_kept")}
	fake.deleteErr = errors.New("the runtime would not remove it")
	n := reapNode(t, fake, []string{"tpc_kept"}, nil)

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err == nil {
		t.Fatal("resources left on the machine were reported as a clean sweep")
	}

	if !strings.Contains(err.Error(), "distributed-topic-tpc_stuck") {
		t.Fatalf("the failure reads %q; want it naming the resource still on the machine", err)
	}
	if len(reap.Reaped) != 0 {
		t.Fatalf("reaped %v, want nothing: the delete was refused", reap.Reaped)
	}
	if len(reap.Kept) != 1 || reap.Kept[0] != "tpc_kept" {
		t.Fatalf("kept %v, want the claimed topic kept despite the failure", reap.Kept)
	}
	// It was genuinely attempted, and only for the unclaimed topic.
	if got := awaitCall(t, fake.deletes); got != "tpc_stuck" {
		t.Fatalf("attempted %q, want tpc_stuck", got)
	}
	assertQuiet(t, fake.deletes)
}

// TestStartupReapDeletesNothingWhenTheHubCannotBeAsked is the failure this
// whole design is against. The tunnel is up enough to try and the hub does not
// answer — and the machine is full of resources whose topics are, as far as
// anything here can see, absent. Not one of them goes: a claim that cannot be
// established is not a claim that failed.
func TestStartupReapDeletesNothingWhenTheHubCannotBeAsked(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_one"), archived("tpc_two")}
	n := reapNode(t, fake, nil, errors.New("the hub did not answer"))

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err == nil {
		t.Fatal("a hub that did not answer was reported as success")
	}

	if reap.Undecided == "" {
		t.Fatal("the reap deleted nothing and did not say why")
	}
	if len(reap.Reaped) != 0 {
		t.Fatalf("reaped %v with no claim to go on", reap.Reaped)
	}
	assertQuiet(t, fake.deletes)
}

// TestStartupReapDeletesNothingWithoutAHubToAsk is the same rule one step
// earlier: a node with no hub wired has no authority to ask at all. It is not
// an error — a hubless node is a supported thing to be — but it reaps nothing
// and says so, because every topic on the machine would otherwise look
// unclaimed.
func TestStartupReapDeletesNothingWithoutAHubToAsk(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_one")}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err != nil {
		t.Fatalf("a node with no hub is not a failure: %v", err)
	}

	if reap.Undecided == "" {
		t.Fatal("a node with no hub reaped nothing and did not say why")
	}
	if len(reap.Reaped) != 0 {
		t.Fatalf("reaped %v with no hub to claim anything", reap.Reaped)
	}
	assertQuiet(t, fake.deletes)
}

// TestStartupReapKeepsTopicsThatOutlivedThisNodesIdentity is the machine wipe
// this endpoint's shape exists to prevent, and the reason the reap asks about
// topics rather than about itself.
//
// An operator moves their hub to a new hostname or port. The node's credential
// is for the old URL, so it is discarded and the node enrolls afresh — and a
// token enrollment always mints a brand-new node id, never reusing the row. So
// this node is now a stranger with no topics of its own, while the topics its
// VMs belong to are alive under the previous id and visible in the operator's
// list.
//
// Ask "which topics do I have" and the honest answer is `none`, and acting on
// it destroys work the operator can still see. Ask "do these topics exist" and
// the answer is the truth about the resources, whoever is asking.
func TestStartupReapKeepsTopicsThatOutlivedThisNodesIdentity(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_running"), archived("tpc_idle")}
	// The hub still has both, filed under the identity this node used to be.
	n := reapNode(t, fake, []string{"tpc_running", "tpc_idle"}, nil)

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}

	if len(reap.Reaped) != 0 {
		t.Fatalf("reaped %v; those topics still exist and the machine would have been wiped", reap.Reaped)
	}
	if len(reap.Kept) != 2 {
		t.Fatalf("kept %v, want both topics", reap.Kept)
	}
	assertQuiet(t, fake.deletes)
}

// And the other half of the same rule: a node in exactly that position still
// reaps what the hub really has forgotten. The identity it enrolled under
// never enters the decision either way, so a re-enrolled node is neither
// paralysed nor dangerous — it is simply answering the right question.
func TestStartupReapStillRemovesForgottenTopicsAfterARe_enrollment(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_alive"), held("tpc_forgotten")}
	n := reapNode(t, fake, []string{"tpc_alive"}, nil)

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}

	if len(reap.Reaped) != 1 || reap.Reaped[0] != "tpc_forgotten" {
		t.Fatalf("reaped %v, want only the topic the hub no longer has", reap.Reaped)
	}
	if len(reap.Kept) != 1 || reap.Kept[0] != "tpc_alive" {
		t.Fatalf("kept %v, want the surviving topic", reap.Kept)
	}
	if got := awaitCall(t, fake.deletes); got != "tpc_forgotten" {
		t.Fatalf("deleted %q, want tpc_forgotten", got)
	}
	assertQuiet(t, fake.deletes)
}

// TestStartupReapDeletesNothingWhenTheMachineCannotBeListed is the third way
// of not knowing, and it is listed first in the sweep for a reason: a runtime
// that cannot say what is on the machine cannot say what is missing from it
// either. The hub is never even asked.
func TestStartupReapDeletesNothingWhenTheMachineCannotBeListed(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventoryErr = errors.New("the runtime is not answering")
	asked := false
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxClaims(func(context.Context, []string) ([]string, error) {
		asked = true

		return nil, nil
	})

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err == nil {
		t.Fatal("a runtime that would not list was reported as success")
	}

	if reap.Undecided == "" {
		t.Fatal("the reap deleted nothing and did not say why")
	}
	if asked {
		t.Fatal("the hub was asked about a machine nothing could enumerate")
	}
	assertQuiet(t, fake.deletes)
}

// A topic nothing claims takes its project images with it: an image no other
// topic wants leaves the runtime's cache, and one that another topic still
// boots stays — which is what makes the cache worth keeping at all.
func TestReapingATopicReleasesTheImagesNothingElseWants(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.inventory = []vm.TopicResources{held("tpc_gone"), held("tpc_stays")}
	n := reapNode(t, fake, []string{"tpc_stays"}, nil)

	index := &builtimage.Index{Path: filepath.Join(t.TempDir(), builtimage.FileName)}
	shared := vm.BuiltImageRef(recordedDigest)
	for _, topic := range []string{"tpc_gone", "tpc_stays"} {
		if err := index.Add(topic, recordedDigest, shared); err != nil {
			t.Fatal(err)
		}
	}
	soloDigest := "sha256:" + strings.Repeat("c", 64)
	if err := index.Add("tpc_gone", soloDigest, vm.BuiltImageRef(soloDigest)); err != nil {
		t.Fatal(err)
	}
	n.UseBuiltImages(index)

	reap, err := n.ReapUnclaimedSandboxes(t.Context())
	if err != nil {
		t.Fatalf("ReapUnclaimedSandboxes: %v", err)
	}
	if !slices.Equal(reap.Reaped, []string{"tpc_gone"}) {
		t.Fatalf("reaped %v, want the unclaimed topic", reap.Reaped)
	}

	// The image only the reaped topic wanted, and the reference a release
	// before the digest-keyed cache would have loaded that topic's build
	// under — nothing else knows about the second, so the topic takes it.
	removed := []string{awaitCall(t, fake.removedImages), awaitCall(t, fake.removedImages)}
	slices.Sort(removed)
	want := []string{vm.BuiltImageRef(soloDigest), vm.PreviousTopicImageRef("tpc_gone")}
	slices.Sort(want)
	if !slices.Equal(removed, want) {
		t.Fatalf("the reap removed %v, want %v", removed, want)
	}
	assertQuiet(t, fake.removedImages)
	if _, held, err := index.Holds(recordedDigest); err != nil || !held {
		t.Fatalf("the image the surviving topic boots was dropped: %v, %v", held, err)
	}
}
