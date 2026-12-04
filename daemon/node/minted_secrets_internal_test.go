package node

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// restoredWriter records what a sweep wrote to a reattached VM, and answers
// what that VM's boot registered the way the runtime's label does.
type restoredWriter struct {
	mu         sync.Mutex
	replaced   map[string]string
	removed    []string
	registered []string
	recorded   bool
	// fail is a runtime that will not say what the boot recorded.
	fail error
}

func (w *restoredWriter) ReplaceSecretValues(_ context.Context, _ string, _ uint64, values map[string]string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.replaced = values
	return nil
}

func (w *restoredWriter) RemoveSecrets(_ context.Context, _ string, _ uint64, names []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.removed = append(w.removed, names...)
	return nil
}

func (w *restoredWriter) RegisteredMintedSecrets(context.Context, string, uint64) ([]string, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fail != nil {
		return nil, false, w.fail
	}
	return w.registered, w.recorded, nil
}

// restoredNode holds one reattached preparation, the hub approvals the caller
// names, and a record of every notice the sweep raises.
func restoredNode(t *testing.T, minted func(grant string) (gcp.Token, error), approved ...string) (*Node, *[]protocol.Notice) {
	t.Helper()
	notices := &[]protocol.Notice{}
	n := &Node{
		prep: map[string]*sandboxPrep{},
		cfg:  Config{AnnounceNotice: func(notice protocol.Notice) { *notices = append(*notices, notice) }},
	}
	// A preparation as reconciliation restores one: ready, no checkout, and no
	// minted bookkeeping at all.
	n.prep["tpc_restored"] = &sandboxPrep{status: prepReady, generation: 3}
	grants := []vault.Grant{
		{ID: "vgr_agent", Kind: vault.AgentGrant, Name: "staging"},
		{ID: "vgr_retired", Kind: vault.SecretGrant, Name: "OLD_TOKEN", Retired: true},
	}
	for _, name := range approved {
		grants = append(grants, vault.Grant{ID: "vgr_" + name, Kind: vault.SecretGrant, Name: name})
	}
	n.UseVault(func(context.Context, string) (vault.Status, error) {
		return vault.Status{AccessEpoch: 4, Enabled: true, Grants: grants}, nil
	}, nil, func(_ context.Context, topic, grant string, epoch uint64) (gcp.Token, error) {
		if topic != "tpc_restored" || epoch != 4 {
			t.Errorf("wrong minting authority: %s/%s@%d", topic, grant, epoch)
		}
		return minted(grant)
	}, nil, nil)
	return n, notices
}

// TestARestoredPreparationMintsWhatItsBootRegistered: a node that restarted
// reattaches a running VM and holds no record of when its minted values run
// out. Undated is not "good for another hour" — the first sweep mints again the
// names the boot itself recorded on the sandbox.
func TestARestoredPreparationMintsWhatItsBootRegistered(t *testing.T) {
	n, _ := restoredNode(t, func(grant string) (gcp.Token, error) {
		if grant != "vgr_NPM_TOKEN" {
			t.Errorf("minted for %s, which this VM never registered", grant)
		}
		return gcp.Token{AccessToken: "minted-after-restart", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}, "NPM_TOKEN")

	if got := n.mintedSecretTopics(time.Now()); !slices.Equal(got, []string{"tpc_restored"}) {
		t.Fatalf("due topics = %v, want the reattached one", got)
	}
	writer := &restoredWriter{registered: []string{"NPM_TOKEN"}, recorded: true}
	n.rotateMintedSecrets(t.Context(), writer, "tpc_restored", time.Now())
	if writer.replaced["NPM_TOKEN"] != "minted-after-restart" || len(writer.replaced) != 1 {
		t.Fatalf("replaced = %v, want the one registered minted secret", writer.replaced)
	}

	// Dated now, so the next sweep leaves it alone rather than minting again.
	if got := n.mintedSecretTopics(time.Now()); len(got) != 0 {
		t.Fatalf("due topics = %v, want none once the values are dated", got)
	}
}

// An approval the project has stopped declaring was never registered on this
// VM: nothing is minted for it, nothing is removed, and nothing is said.
func TestAnApprovalThisVMNeverRegisteredIsNothingToDo(t *testing.T) {
	n, notices := restoredNode(t, func(grant string) (gcp.Token, error) {
		if grant != "vgr_NPM_TOKEN" {
			t.Errorf("minted for %s, which this VM never registered", grant)
		}
		return gcp.Token{AccessToken: "still-serving", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}, "NPM_TOKEN", "UNDECLARED_TOKEN")

	writer := &restoredWriter{registered: []string{"NPM_TOKEN"}, recorded: true}
	n.rotateMintedSecrets(t.Context(), writer, "tpc_restored", time.Now())
	if len(writer.replaced) != 1 || writer.replaced["NPM_TOKEN"] == "" {
		t.Fatalf("replaced = %v, want only the registered name", writer.replaced)
	}
	if len(writer.removed) != 0 {
		t.Fatalf("removed = %v, want nothing: the name is not on this VM", writer.removed)
	}
	if len(*notices) != 0 {
		t.Fatalf("notices = %v, want none for an approval this VM never registered", *notices)
	}
}

// A VM prepared before the node recorded its registered names cannot be
// rotated, and nothing is guessed in the fact's place. Nor is anything said: a
// restored preparation has no checkout, so whether the project still declares
// the approval the hub holds is out of reach, and the upgrade note carries the
// one restart this needs.
func TestAnUnrecordedBootIsNotGuessedAt(t *testing.T) {
	n, notices := restoredNode(t, func(grant string) (gcp.Token, error) {
		t.Errorf("minted %s for a VM whose registered names are unknown", grant)
		return gcp.Token{}, nil
	}, "NPM_TOKEN")

	writer := &restoredWriter{}
	n.rotateMintedSecrets(t.Context(), writer, "tpc_restored", time.Now())
	if len(writer.replaced) != 0 || len(writer.removed) != 0 {
		t.Fatalf("wrote %v / %v to a VM whose registered names are unknown", writer.replaced, writer.removed)
	}
	if len(*notices) != 0 {
		t.Fatalf("notices = %v, want none", *notices)
	}
	// Asked once: the answer cannot change until the topic is restarted.
	if got := n.mintedSecretTopics(time.Now()); len(got) != 0 {
		t.Fatalf("due topics = %v, want none", got)
	}
}

// A runtime that will not say what a boot registered is held back the way a hub
// that is away is: nothing is minted, the condition is named once, and the
// topic is left alone until the backoff passes rather than asked every tick.
func TestAnUnreadableBootRecordBacksOff(t *testing.T) {
	n, notices := restoredNode(t, func(grant string) (gcp.Token, error) {
		t.Errorf("minted %s without knowing what the VM registered", grant)
		return gcp.Token{}, nil
	}, "NPM_TOKEN")

	now := time.Now()
	writer := &restoredWriter{fail: errors.New("the runtime is away")}
	n.rotateMintedSecrets(t.Context(), writer, "tpc_restored", now)
	if len(writer.replaced) != 0 || len(writer.removed) != 0 {
		t.Fatalf("wrote %v / %v without reading the boot's record", writer.replaced, writer.removed)
	}
	if len(*notices) != 1 || !strings.Contains((*notices)[0].Title, "registered") {
		t.Fatalf("notices = %v, want one line naming the unreadable record", *notices)
	}
	if got := n.mintedSecretTopics(now.Add(secretRetryAfter - time.Second)); len(got) != 0 {
		t.Fatalf("due topics = %v inside the backoff, want none", got)
	}
	if got := n.mintedSecretTopics(now.Add(secretRetryAfter + time.Second)); !slices.Equal(got, []string{"tpc_restored"}) {
		t.Fatalf("due topics = %v after the backoff, want the topic again", got)
	}
}

// TestATopicHoldingAnInjectionIsAskedAboutOnACadence: renewal alone would ask
// the hub only when a value neared its end, so a withdrawal would sit on the
// running VM for most of an hour. A topic that holds an injection is visited on
// its own clock instead, and the withdrawal it finds there takes effect while
// the value it holds is nowhere near expiry.
func TestATopicHoldingAnInjectionIsAskedAboutOnACadence(t *testing.T) {
	t.Parallel()

	now := time.Now()
	fresh := mintedSecret{issuedAt: now, expiresAt: now.Add(time.Hour)}
	n := &Node{prep: map[string]*sandboxPrep{
		"tpc_holding": {
			status:          prepReady,
			generation:      3,
			mintedRead:      true,
			mintedCheckedAt: now,
			mintedSecrets:   map[string]mintedSecret{"NPM_TOKEN": fresh},
		},
		// A topic that holds nothing has nothing to withdraw, so it is never
		// asked about — the cadence costs a hub read per minting topic only.
		"tpc_empty": {
			status:          prepReady,
			mintedRead:      true,
			mintedCheckedAt: now,
			mintedSecrets:   map[string]mintedSecret{},
		},
	}}

	if due := n.mintedSecretTopics(now.Add(secretApprovalTick - time.Second)); len(due) != 0 {
		t.Fatalf("due before the tick = %v, want none: the value has most of its hour left", due)
	}
	if due := n.mintedSecretTopics(now.Add(secretApprovalTick + time.Second)); !slices.Equal(due, []string{"tpc_holding"}) {
		t.Fatalf("due after the tick = %v, want the topic that holds an injection", due)
	}

	// And the visit is what observes the withdrawal: the hub no longer approves
	// the name, so the value leaves the VM although it is good for another hour.
	writer := &restoredWriter{registered: []string{"NPM_TOKEN"}, recorded: true}
	n.UseVault(func(context.Context, string) (vault.Status, error) {
		return vault.Status{Enabled: true, AccessEpoch: 4}, nil
	}, nil, func(context.Context, string, string, uint64) (gcp.Token, error) {
		t.Error("a withdrawn injection was minted")
		return gcp.Token{}, nil
	}, nil, nil)
	n.rotateMintedSecrets(t.Context(), writer, "tpc_holding", now.Add(secretApprovalTick+time.Second))
	if got := writer.removed; !slices.Equal(got, []string{"NPM_TOKEN"}) {
		t.Fatalf("removed = %v, want the withdrawn injection off the VM", got)
	}
}
