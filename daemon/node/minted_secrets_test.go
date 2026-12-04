package node_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// The project that mints one value. Its hosts stay in `secrets.allow`, which is
// what says where the minted value may travel and what puts the placeholder in
// the guest's environment.
const mintingProject = `
secrets:
  allow:
    NPM_TOKEN: [europe-npm.pkg.dev]
integrations:
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
`

// A project declaring two injections, for the selection cases: one selected is
// one registered, and the other is not in the guest at all.
const twoInjectionProject = `
secrets:
  allow:
    NPM_TOKEN: [europe-npm.pkg.dev]
    MAVEN_TOKEN: [europe-maven.pkg.dev]
integrations:
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
    - name: MAVEN_TOKEN
      gcp:
        serviceAccount: maven-reader@artifacts-home.iam.gserviceaccount.com
`

const mintingAccount = "npm-reader@artifacts-home.iam.gserviceaccount.com"

// mintedHub is a real hub on loopback: the two routes the node uses to keep a
// minted secret live, answering real JSON over real HTTP, so the node's own
// requests, decoding and status handling are what the test exercises.
type mintedHub struct {
	server *httptest.Server

	mu sync.Mutex
	// approved is the topic's current minted-secret grants by environment
	// variable name; emptying it is the operator withdrawing the approval.
	approved map[string]string
	epoch    uint64
	// values is what the next mint of each name answers with.
	values map[string]string
	// refuse, when set, is the status every mint answers with.
	refuse int
	// enabled is the topic's GCP auth master switch, which gates the injections
	// under it exactly as it gates an agent profile.
	enabled bool
	// minted records every grant and epoch the node asked to mint, and read
	// counts the approval reads, which is what a topic costs per sweep.
	minted []string
	read   int
}

// mintedLifetime is how long the stub's values are good for, matching the hub's
// own minted-secret lifetime: the sweep's refresh window is a fraction of it.
const mintedLifetime = time.Hour

func newMintedHub(t *testing.T) *mintedHub {
	t.Helper()
	h := &mintedHub{
		enabled:  true,
		approved: map[string]string{"NPM_TOKEN": "vgr_npm"},
		epoch:    9,
		values:   map[string]string{"NPM_TOKEN": "minted-first"},
	}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch r.URL.Path {
		case "/vault-profiles":
			h.read++
			grants := []vault.Grant{}
			for _, name := range slices.Sorted(maps.Keys(h.approved)) {
				grants = append(grants, vault.Grant{
					ID: h.approved[name], Kind: vault.SecretGrant, Name: name,
					GCP:     vault.GCPIdentity{ServiceAccount: mintingAccount},
					Network: vault.Network{Allow: []string{"europe-npm.pkg.dev"}},
				})
			}
			if err := json.NewEncoder(w).Encode(vault.Status{
				AccessEpoch: h.epoch, Enabled: h.enabled, Grants: grants,
			}); err != nil {
				t.Error(err)
			}
		case "/secret-token":
			var asked struct {
				TopicID     string `json:"topicId"`
				GrantID     string `json:"grantId"`
				AccessEpoch uint64 `json:"accessEpoch"`
			}
			if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
				t.Error(err)
			}
			h.minted = append(h.minted, fmt.Sprintf("%s@%d", asked.GrantID, asked.AccessEpoch))
			if h.refuse != 0 {
				w.WriteHeader(h.refuse)
				return
			}
			name := ""
			for known, id := range h.approved {
				if id == asked.GrantID {
					name = known
				}
			}
			if name == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if err := json.NewEncoder(w).Encode(gcp.Token{
				AccessToken: h.values[name], ExpiresAt: time.Now().Add(mintedLifetime),
			}); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.server.Close)
	return h
}

// profiles and mint are the node's vault seams over real HTTP, reading a
// refusal the way hublink does — by status, never by its words. hublink's own
// test holds the production wiring to the same rule.
func (h *mintedHub) profiles(ctx context.Context, topic string) (vault.Status, error) {
	response, err := h.call(ctx, http.MethodGet, "/vault-profiles?topic="+topic, nil)
	if err != nil {
		return vault.Status{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return vault.Status{}, fmt.Errorf("hub answered %s", response.Status)
	}
	var status vault.Status
	return status, json.NewDecoder(response.Body).Decode(&status)
}

func (h *mintedHub) mint(ctx context.Context, topic, grant string, epoch uint64) (gcp.Token, error) {
	body, err := json.Marshal(struct {
		TopicID     string `json:"topicId"`
		GrantID     string `json:"grantId"`
		AccessEpoch uint64 `json:"accessEpoch"`
	}{topic, grant, epoch})
	if err != nil {
		return gcp.Token{}, err
	}
	response, err := h.call(ctx, http.MethodPost, "/secret-token", body)
	if err != nil {
		return gcp.Token{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusNotFound {
		return gcp.Token{}, fmt.Errorf("%w: hub answered %s", vault.ErrSecretWithdrawn, response.Status)
	}
	if response.StatusCode != http.StatusOK {
		return gcp.Token{}, fmt.Errorf("hub answered %s", response.Status)
	}
	var token gcp.Token
	return token, json.NewDecoder(response.Body).Decode(&token)
}

func (h *mintedHub) call(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, h.server.URL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	return h.server.Client().Do(request)
}

func (h *mintedHub) asked() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.minted)
}

func (h *mintedHub) reads() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.read
}

func (h *mintedHub) set(change func(*mintedHub)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(h)
}

// mintingSandbox records what the sweep writes to a running VM. Values only:
// the placeholder and the destinations are not restated, so they cannot drift.
type mintingSandbox struct {
	*recordingSandbox

	mu       sync.Mutex
	replaced []map[string]string
	removed  [][]string
	broken   bool
	// registered is what a boot recorded on the VM, which only a preparation
	// restored after a node restart reads.
	registered []string
	recorded   bool
}

func (m *mintingSandbox) ReplaceSecretValues(_ context.Context, _ string, _ uint64, values map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(values) == 0 {
		return nil
	}
	if m.broken {
		return fmt.Errorf("the runtime is away")
	}
	m.replaced = append(m.replaced, maps.Clone(values))
	return nil
}

func (m *mintingSandbox) RemoveSecrets(_ context.Context, _ string, _ uint64, names []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(names) == 0 {
		return nil
	}
	if m.broken {
		return fmt.Errorf("the runtime is away")
	}
	m.removed = append(m.removed, slices.Clone(names))
	return nil
}

func (m *mintingSandbox) RegisteredMintedSecrets(context.Context, string, uint64) ([]string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.registered), m.recorded, nil
}

func (m *mintingSandbox) writes() ([]map[string]string, [][]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.replaced), slices.Clone(m.removed)
}

// mintingNode is a sandbox-capable node wired to a loopback hub, with its
// notices on one channel.
func mintingNode(t *testing.T, hub *mintedHub) (*node.Node, *mintingSandbox, chan protocol.Notice) {
	t.Helper()
	notices := make(chan protocol.Notice, 16)
	n := nodeWith(t, node.Config{
		AnnounceNotice: func(notice protocol.Notice) { notices <- notice },
	})
	manager := &mintingSandbox{recordingSandbox: newRecordingSandbox()}
	n.UseSandbox(manager, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseVault(hub.profiles, nil, hub.mint, nil, nil)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	preparedMarks(t, n)
	return n, manager, notices
}

// TestAMintedSecretIsObtainedBeforeTheBoot: the runtime only serves a secret
// the boot registered, so the value has to exist before the VM does. The mint
// names the approved grant at the topic's current epoch, and a topic whose
// selected injection will not mint fails its preparation naming it, rather than
// booting a placeholder that stands for nothing. A declared injection nobody
// selected is a different case entirely — see
// TestAnUnselectedInjectionIsNotInTheGuestAtAll.
func TestAMintedSecretIsObtainedBeforeTheBoot(t *testing.T) {
	t.Parallel()
	hub := newMintedHub(t)
	n, _, _ := mintingNode(t, hub)

	checkout := sandboxedCheckoutWithConfig(t, mintingProject)
	if err := n.AcceptLifecycleCommand(prepareCommand(t, "tpc_minted", checkout)); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, n, "tpc_minted", "ready")
	if got := hub.asked(); !slices.Equal(got, []string{"vgr_npm@9"}) {
		t.Fatalf("minted %v, want one mint of the approved grant at the current epoch", got)
	}

	for _, refusal := range []struct {
		topic   string
		arrange func(*mintedHub)
	}{
		{"tpc_unmintable", func(h *mintedHub) { h.refuse = http.StatusConflict }},
		{"tpc_empty", func(h *mintedHub) { h.values["NPM_TOKEN"] = "" }},
	} {
		t.Run(refusal.topic, func(t *testing.T) {
			t.Parallel()
			hub := newMintedHub(t)
			hub.set(refusal.arrange)
			n, _, _ := mintingNode(t, hub)
			if err := n.AcceptLifecycleCommand(prepareCommand(t, refusal.topic, sandboxedCheckoutWithConfig(t, mintingProject))); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			prep := awaitPrep(t, n, refusal.topic, "failed")
			if !strings.Contains(prep.Failure, "NPM_TOKEN") {
				t.Fatalf("failure %q does not name the secret", prep.Failure)
			}
		})
	}
}

// TestTheSweepRenewsWithdrawsAndWaitsOut: one node-wide sweep with the clock
// injected. A value with most of its lifetime left is left alone, a value near
// its end is re-minted onto the running VM, a hub that is briefly away changes
// nothing and says so, and a withdrawn approval is removed.
func TestTheSweepRenewsWithdrawsAndWaitsOut(t *testing.T) {
	t.Parallel()
	hub := newMintedHub(t)
	n, manager, notices := mintingNode(t, hub)
	if err := n.AcceptLifecycleCommand(prepareCommand(t, "tpc_minted", sandboxedCheckoutWithConfig(t, mintingProject))); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, n, "tpc_minted", "ready")
	drainNotices(notices)

	// Well inside the value's lifetime: nothing to do, and nothing asked of
	// the hub, because the node knows when what it holds runs out.
	n.SweepMintedSecrets(t.Context(), time.Now().Add(10*time.Minute))
	if replaced, removed := manager.writes(); len(replaced) != 0 || len(removed) != 0 {
		t.Fatalf("a fresh value was rotated: %v %v", replaced, removed)
	}
	if got := hub.asked(); len(got) != 1 {
		t.Fatalf("the hub was asked %v, want only the preparation's mint", got)
	}

	// Near the end of the lifetime, with the hub away: the value that is
	// serving stays, and the operator is told rather than the topic stopped.
	hub.set(func(h *mintedHub) { h.refuse = http.StatusServiceUnavailable })
	n.SweepMintedSecrets(t.Context(), time.Now().Add(50*time.Minute))
	if replaced, removed := manager.writes(); len(replaced) != 0 || len(removed) != 0 {
		t.Fatalf("a failed mint changed the running VM: %v %v", replaced, removed)
	}
	notice := awaitNotice(t, notices)
	if notice.Cleared || !strings.Contains(notice.Title+notice.Detail, "NPM_TOKEN") {
		t.Fatalf("notice = %+v, want a raised one naming the secret", notice)
	}

	// A failed mint is held back rather than retried every tick: minting is a
	// paid upstream call, and a broken approval would otherwise cost one a
	// minute for as long as the topic runs.
	n.SweepMintedSecrets(t.Context(), time.Now().Add(51*time.Minute))
	if got := hub.asked(); len(got) != 2 {
		t.Fatalf("the hub was asked %v, want no attempt inside the backoff", got)
	}

	// The hub comes back: past the backoff the new value lands on the running
	// VM and the notice clears, because the condition it named no longer holds.
	hub.set(func(h *mintedHub) { h.refuse = 0; h.values["NPM_TOKEN"] = "minted-second" })
	n.SweepMintedSecrets(t.Context(), time.Now().Add(56*time.Minute))
	replaced, _ := manager.writes()
	if len(replaced) != 1 || replaced[0]["NPM_TOKEN"] != "minted-second" {
		t.Fatalf("replaced = %v, want the newly minted value", replaced)
	}
	if cleared := awaitNotice(t, notices); !cleared.Cleared {
		t.Fatalf("notice = %+v, want the raised one cleared", cleared)
	}

	// Withdrawal is the operator's decision and takes effect on this pass.
	hub.set(func(h *mintedHub) { h.approved = map[string]string{} })
	n.SweepMintedSecrets(t.Context(), time.Now().Add(100*time.Minute))
	_, removed := manager.writes()
	if len(removed) != 1 || !slices.Equal(removed[0], []string{"NPM_TOKEN"}) {
		t.Fatalf("removed = %v, want the withdrawn secret", removed)
	}
	withdrawn := awaitNotice(t, notices)
	if withdrawn.Cleared || !strings.Contains(withdrawn.Title, "no longer approved") {
		t.Fatalf("notice = %+v, want one saying the secret was withdrawn", withdrawn)
	}

	// The VM goes on running without it, so the notice stands: nothing clears
	// it, and the topic has nothing left to sweep.
	n.SweepMintedSecrets(t.Context(), time.Now().Add(120*time.Minute))
	select {
	case later := <-notices:
		t.Fatalf("a withdrawn topic was swept again and said %+v", later)
	case <-time.After(50 * time.Millisecond):
	}
}

// TestTheMasterSwitchWithdrawsTheInjectionsUnderIt: an injection lives inside
// the GCP auth integration, so turning that integration off withdraws it — the
// sweep removes the value from the running VM the way an unapproved one goes,
// and a topic prepared with it off never boots holding it.
func TestTheMasterSwitchWithdrawsTheInjectionsUnderIt(t *testing.T) {
	t.Parallel()
	hub := newMintedHub(t)
	n, manager, notices := mintingNode(t, hub)
	if err := n.AcceptLifecycleCommand(prepareCommand(t, "tpc_minted", sandboxedCheckoutWithConfig(t, mintingProject))); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, n, "tpc_minted", "ready")
	drainNotices(notices)

	hub.set(func(h *mintedHub) { h.enabled = false })
	// Inside the refresh window, which is when a value is looked at at all.
	n.SweepMintedSecrets(t.Context(), time.Now().Add(50*time.Minute))
	_, removed := manager.writes()
	if len(removed) != 1 || !slices.Equal(removed[0], []string{"NPM_TOKEN"}) {
		t.Fatalf("removed = %v, want the injection the master switch withdrew", removed)
	}
	notice := awaitNotice(t, notices)
	if notice.Cleared || !strings.Contains(notice.Title, "no longer approved") {
		t.Fatalf("notice = %+v, want one saying the injection was withdrawn", notice)
	}

	// And a topic prepared while it is off boots without the injection at all:
	// with the master switch off nothing is selected, and an unselected
	// injection is not a failure. Its own node, so the channel it reads is not
	// the first topic's.
	offHub := newMintedHub(t)
	offHub.set(func(h *mintedHub) { h.enabled = false })
	off, offManager, _ := mintingNode(t, offHub)
	if err := off.AcceptLifecycleCommand(
		prepareCommand(t, "tpc_off", sandboxedCheckoutWithConfig(t, mintingProject)),
	); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, off, "tpc_off", "ready")
	if got := <-offManager.secrets; len(got) != 0 {
		t.Fatalf("a topic prepared with the master switch off registered %v", got)
	}
}

// TestAnUnselectedInjectionIsNotInTheGuestAtAll: a name the project declares
// and the operator did not select is not a half-present secret. It is not
// registered with the runtime, no variable is set for it in the guest, and the
// preparation does not fail over it — the same as a profile nobody selected.
func TestAnUnselectedInjectionIsNotInTheGuestAtAll(t *testing.T) {
	t.Parallel()

	for _, selection := range []struct {
		name     string
		approved map[string]string
		want     []string
	}{
		{"one of two", map[string]string{"NPM_TOKEN": "vgr_npm"}, []string{"NPM_TOKEN"}},
		{"neither", map[string]string{}, nil},
		{
			"both",
			map[string]string{"NPM_TOKEN": "vgr_npm", "MAVEN_TOKEN": "vgr_maven"},
			[]string{"MAVEN_TOKEN", "NPM_TOKEN"},
		},
	} {
		t.Run(selection.name, func(t *testing.T) {
			t.Parallel()
			hub := newMintedHub(t)
			hub.set(func(h *mintedHub) {
				h.approved = selection.approved
				h.values = map[string]string{"NPM_TOKEN": "npm-value", "MAVEN_TOKEN": "maven-value"}
			})
			n, manager, _ := mintingNode(t, hub)
			topic := "tpc_" + strings.ReplaceAll(selection.name, " ", "_")
			if err := n.AcceptLifecycleCommand(
				prepareCommand(t, topic, sandboxedCheckoutWithConfig(t, twoInjectionProject)),
			); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			awaitPrep(t, n, topic, "ready")

			// What the boot registered with the runtime, which is also what
			// gives the guest a variable and opens the value's egress.
			registered := []string{}
			for _, secret := range <-manager.secrets {
				for _, name := range []string{"NPM_TOKEN", "MAVEN_TOKEN"} {
					if strings.Contains(secret.String(), name) {
						registered = append(registered, name)
					}
				}
			}
			slices.Sort(registered)
			if !slices.Equal(registered, selection.want) {
				t.Fatalf("registered %v, want %v", registered, selection.want)
			}
			// And nothing was minted for a name nobody selected.
			for _, asked := range hub.asked() {
				if strings.HasPrefix(asked, "vgr_maven") && !slices.Contains(selection.want, "MAVEN_TOKEN") {
					t.Fatalf("minted %s for an unselected injection", asked)
				}
			}
		})
	}
}

// TestASweepWithNoMintedSecretsAsksTheHubOnce: a topic that mints nothing must
// not cost a hub round trip every minute, and the sweep has to be able to tell
// it from a topic nobody has asked about yet.
func TestASweepWithNoMintedSecretsAsksTheHubOnce(t *testing.T) {
	t.Parallel()
	hub := newMintedHub(t)
	hub.set(func(h *mintedHub) { h.approved = map[string]string{} })
	n, manager, _ := mintingNode(t, hub)
	if err := n.AcceptLifecycleCommand(prepareCommand(t, "tpc_plain", sandboxedCheckout(t))); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, n, "tpc_plain", "ready")

	before := hub.reads()
	for _, minute := range []int{1, 2, 3} {
		n.SweepMintedSecrets(t.Context(), time.Now().Add(time.Duration(minute)*time.Minute))
	}
	if got := hub.asked(); len(got) != 0 {
		t.Fatalf("the hub minted %v for a project that declares no minted secret", got)
	}
	// The preparation read the approvals once; the sweeps after it cost
	// nothing, which is what the read mark exists for.
	if got := hub.reads(); got != before {
		t.Fatalf("the hub was read %d more times, want none after the preparation", got-before)
	}
	if replaced, removed := manager.writes(); len(replaced) != 0 || len(removed) != 0 {
		t.Fatalf("a topic with no minted secrets was modified: %v %v", replaced, removed)
	}
}

func awaitNotice(t *testing.T, notices chan protocol.Notice) protocol.Notice {
	t.Helper()
	select {
	case notice := <-notices:
		return notice
	case <-time.After(callBudget):
		t.Fatal("no notice arrived")
		return protocol.Notice{}
	}
}

func drainNotices(notices chan protocol.Notice) {
	for {
		select {
		case <-notices:
		default:
			return
		}
	}
}

// TestASecretApprovedAfterTheBootIsNotAddedToTheRunningVM: the runtime replaces
// a secret the boot registered and refuses to add one it has no destinations
// for, so a name approved later would take the whole modification down with it
// — and it is not live in the guest either way. It waits for a restart, and the
// values that are registered go on being renewed beside it.
func TestASecretApprovedAfterTheBootIsNotAddedToTheRunningVM(t *testing.T) {
	t.Parallel()
	hub := newMintedHub(t)
	n, manager, _ := mintingNode(t, hub)
	if err := n.AcceptLifecycleCommand(prepareCommand(t, "tpc_minted", sandboxedCheckoutWithConfig(t, mintingProject))); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	awaitPrep(t, n, "tpc_minted", "ready")

	hub.set(func(h *mintedHub) {
		h.approved["PYPI_TOKEN"] = "vgr_pypi"
		h.values["PYPI_TOKEN"] = "minted-late"
		h.values["NPM_TOKEN"] = "minted-second"
	})
	n.SweepMintedSecrets(t.Context(), time.Now().Add(50*time.Minute))
	replaced, removed := manager.writes()
	if len(replaced) != 1 || len(replaced[0]) != 1 || replaced[0]["NPM_TOKEN"] != "minted-second" {
		t.Fatalf("replaced = %v, want only the secret this VM booted with", replaced)
	}
	if len(removed) != 0 {
		t.Fatalf("removed = %v, want nothing withdrawn", removed)
	}
}

// A project can claim a harness login's host with an injection, and the SBX
// conflict rule then withholds the login. Whether it really claims it depends
// on the operator's selection, and that has to be settled before the grants are
// composed: a name this topic will never hold takes nothing, so the login is
// brokered as usual and there is no warning about a secret that is not there.
const loginClaimingProject = `
image: ghcr.io/acme/dev:1
harnesses: [claude-code]
secrets:
  allow:
    ANTHROPIC_API_KEY: [api.anthropic.com]
integrations:
  secrets:
    - name: ANTHROPIC_API_KEY
      gcp:
        serviceAccount: npm-reader@artifacts-home.iam.gserviceaccount.com
`

func TestAnUnselectedInjectionClaimsNoHarnessLogin(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		selected bool
		grants   int
		warnings []string
	}{
		{
			name:   "unselected",
			grants: 1,
		},
		{
			name:     "selected",
			selected: true,
			warnings: []string{
				"anthropic login not brokered: the project claims api.anthropic.com with its own secret (ANTHROPIC_API_KEY)",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hub := newMintedHub(t)
			hub.set(func(h *mintedHub) {
				h.approved = map[string]string{}
				if tc.selected {
					h.approved = map[string]string{"ANTHROPIC_API_KEY": "vgr_anthropic"}
				}
				h.values = map[string]string{"ANTHROPIC_API_KEY": "sk-ant-minted"}
			})
			fake := &mintingSandbox{recordingSandbox: newRecordingSandbox()}
			n := nodeWith(t, node.Config{})
			n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			n.UseVault(hub.profiles, nil, hub.mint, nil, nil)
			sink := &lifecycleSink{}
			n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, sink.announce)
			n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})
			preparedMarks(t, n)

			topic := "tpc_login_" + tc.name
			checkout := sandboxedCheckoutWithConfig(t, loginClaimingProject)
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
				TopicID: topic, OperationID: "opn_" + tc.name, Kind: protocol.OperationPrepare,
				Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets",
				Dir: checkout, ProfileHash: "abc",
				EffectiveSandboxConfig: testSandboxStamp(t, checkout),
			}); err != nil {
				t.Fatalf("accept: %v", err)
			}
			// The grant, or its absence, is decided in composeGrants — which is
			// why the narrowing has to have happened by then.
			if grants := <-fake.oauth; len(grants) != tc.grants {
				t.Fatalf("OAuth grants = %d, want %d", len(grants), tc.grants)
			}
			awaitPrep(t, n, topic, "ready")
			terminal := awaitTerminalLifecycleReport(t, sink)
			if terminal.Status != protocol.OperationSucceeded {
				t.Fatalf("status = %q, want a working topic", terminal.Status)
			}
			if len(terminal.Warnings) != len(tc.warnings) ||
				(len(tc.warnings) == 1 && terminal.Warnings[0] != tc.warnings[0]) {
				t.Fatalf("warnings = %v, want %v", terminal.Warnings, tc.warnings)
			}
		})
	}
}

// The reset path reads the config again and composes its own grants from it, so
// it settles the selection again too.
func TestAnUnselectedInjectionClaimsNoHarnessLoginOnAReset(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		selected bool
		grants   int
	}{
		{name: "unselected", grants: 1},
		{name: "selected", selected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hub := newMintedHub(t)
			hub.set(func(h *mintedHub) {
				h.approved = map[string]string{}
				if tc.selected {
					h.approved = map[string]string{"ANTHROPIC_API_KEY": "vgr_anthropic"}
				}
				h.values = map[string]string{"ANTHROPIC_API_KEY": "sk-ant-minted"}
			})
			fake := &mintingSandbox{recordingSandbox: newRecordingSandbox()}
			n := nodeWith(t, node.Config{})
			n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			n.UseVault(hub.profiles, nil, hub.mint, nil, nil)
			preparedMarks(t, n)

			topic := "tpc_reset_login_" + tc.name
			checkout, _ := gitSandboxCheckout(t, loginClaimingProject)
			prepareSandboxLifecycle(t, n, topic, checkout)
			awaitCall(t, fake.prepared)
			awaitPrep(t, n, topic, "ready")
			drainPreparation(t, fake.recordingSandbox)

			softReset(t, n, topic, checkout)
			awaitCall(t, fake.softResets)
			<-fake.allows
			<-fake.tokens
			if grants := <-fake.oauth; len(grants) != tc.grants {
				t.Fatalf("OAuth grants after the reset = %d, want %d", len(grants), tc.grants)
			}
		})
	}
}
