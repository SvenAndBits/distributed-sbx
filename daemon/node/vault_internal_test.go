package node

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

func TestVaultBearerFencesTopicLifecycleAndLiveApprovals(t *testing.T) {
	n := &Node{prep: map[string]*sandboxPrep{}}
	p := &sandboxPrep{status: prepReady, generation: 2}
	n.prep["mine"] = p
	bearer := vaultTestCredential(t, n, p, 0)
	n.prep["other"] = &sandboxPrep{status: prepReady, generation: 2}
	otherBearer := vaultTestCredential(t, n, n.prep["other"], 0)
	status := vault.Status{Enabled: true, Grants: []vault.Grant{
		{ID: "allowed", Kind: vault.AgentGrant},
		{ID: "build", Kind: vault.BuildGrant},
		{ID: "retired", Kind: vault.AgentGrant, Retired: true},
	}}
	issued := 0
	n.UseVault(func(_ context.Context, topic string) (vault.Status, error) {
		if topic == "other" {
			return vault.Status{Enabled: true, Grants: []vault.Grant{{ID: "other-topic-grant", Kind: vault.AgentGrant}}}, nil
		}
		if topic != "mine" {
			t.Errorf("wrong topic %q", topic)
		}
		return status, nil
	}, func(_ context.Context, topic, grant string, _ uint64) (gcp.Token, error) {
		if (topic != "mine" || grant != "allowed") && (topic != "other" || grant != "other-topic-grant") {
			t.Errorf("wrong token authority: %s/%s", topic, grant)
		}
		issued++
		return gcp.Token{AccessToken: "derived", ExpiresAt: time.Now().Add(time.Minute)}, nil
	}, nil, nil, nil)

	for _, bad := range []string{"", "hub-token", "sst_retired", "vlt_other"} {
		if _, err := n.VaultProfiles(t.Context(), bad); !errors.Is(err, ErrVaultUnauthorized) {
			t.Fatalf("foreign bearer discovery: %v", err)
		}
		if _, err := n.VaultToken(t.Context(), bad, "allowed"); !errors.Is(err, ErrVaultUnauthorized) {
			t.Fatalf("foreign bearer issuance: %v", err)
		}
	}
	profiles, err := n.VaultProfiles(t.Context(), bearer)
	if err != nil || len(profiles) != 1 || profiles[0].ID != "allowed" {
		t.Fatalf("usable profiles = %+v, %v", profiles, err)
	}
	otherProfiles, err := n.VaultProfiles(t.Context(), otherBearer)
	if err != nil || len(otherProfiles) != 1 || otherProfiles[0].ID != "other-topic-grant" {
		t.Fatalf("other topic did not discover its own grant: %+v, %v", otherProfiles, err)
	}
	if _, err := n.VaultToken(t.Context(), otherBearer, "allowed"); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("other topic could use mine's grant: %v", err)
	}
	for _, grant := range []string{"other-topic-grant", "build", "retired"} {
		if _, err := n.VaultToken(t.Context(), bearer, grant); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("grant %s: %v", grant, err)
		}
	}
	if _, err := n.VaultToken(t.Context(), bearer, "allowed"); err != nil || issued != 1 {
		t.Fatalf("authorized issuance: %v, count %d", err, issued)
	}
	status.Enabled = false
	profiles, err = n.VaultProfiles(t.Context(), bearer)
	if err != nil || profiles == nil || len(profiles) != 0 {
		t.Fatalf("disabled discovery = %+v, %v", profiles, err)
	}
	if _, err := n.VaultToken(t.Context(), bearer, "allowed"); !errors.Is(err, ErrVaultDenied) || issued != 1 {
		t.Fatalf("disabled issuance: %v, count %d", err, issued)
	}
	status.Enabled = true
	if _, err := n.VaultToken(t.Context(), bearer, "allowed"); err != nil {
		t.Fatal(err) // Master reenable does not require a harness restart.
	}
	status.Archived = true
	status.AccessEpoch++
	if _, err := n.vaultLaunchEpoch(t.Context(), "mine"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("archived topic admitted a new launch: %v", err)
	}
	if profiles, err := n.VaultProfiles(t.Context(), bearer); !errors.Is(err, ErrVaultUnauthorized) || profiles != nil {
		t.Fatalf("archived discovery: %v, %v", profiles, err)
	}
	status.Archived = false
	if _, err := n.VaultToken(t.Context(), bearer, "allowed"); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("archive left a usable bearer: %v", err)
	}
	fresh := vaultTestCredential(t, n, p, status.AccessEpoch)
	if fresh == bearer {
		t.Fatal("archive did not rotate the bearer")
	}
	// Same-generation reset replaces preparation identity, not just its number.
	n.prep["mine"] = &sandboxPrep{status: prepReady, generation: 2}
	if _, err := n.VaultProfiles(t.Context(), fresh); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("reset preserved old caller: %v", err)
	}
	fresh = vaultTestCredential(t, n, n.prep["mine"], status.AccessEpoch)
	delete(n.prep, "mine")
	if _, err := n.VaultProfiles(t.Context(), fresh); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("deleted topic still authorizes: %v", err)
	}
	if _, err := n.VaultToken(t.Context(), otherBearer, "other-topic-grant"); err != nil {
		t.Fatalf("another topic's lifecycle revoked this topic's grant: %v", err)
	}
}

func TestVaultNetworkUsesApprovedHostsAndReportsTheBootGeneration(t *testing.T) {
	n := &Node{prep: map[string]*sandboxPrep{}}
	p := &sandboxPrep{status: prepPreparing, generation: 7}
	n.prep["topic"] = p
	cfg := &sandbox.Config{}
	cfg.Network.Allow = []string{"project.example", "shared.example"}
	cfg.Integrations = vault.Config{Profiles: map[string]vault.Profile{
		"unapproved": {Network: vault.Network{Allow: []string{"unapproved.example"}}},
	}}
	status := vault.Status{Enabled: true, Grants: []vault.Grant{
		{Kind: vault.AgentGrant, Network: vault.Network{Allow: []string{"shared.example", "cloud.example", "cloud.example"}}},
		{Kind: vault.BuildGrant, Host: "build.example", Network: vault.Network{Allow: []string{"build.example"}}},
		{Kind: vault.BuildGrant, Host: "guest.example", Guest: true},
		{Kind: vault.BuildGrant, Host: "withdrawn.example", Guest: true, Retired: true},
		{Kind: vault.AgentGrant, Retired: true, Network: vault.Network{Allow: []string{"retired.example"}}},
	}}
	reported := false
	n.UseVault(func(context.Context, string) (vault.Status, error) { return status, nil }, nil, nil, nil,
		func(_ context.Context, topic string, generation uint64, operationID, incarnation string, hosts []string) error {
			if incarnation == "" {
				t.Error("network report has no incarnation")
			}
			if topic != "topic" || generation != 7 || !slices.Equal(hosts, []string{"cloud.example", "shared.example"}) {
				t.Errorf("wrong applied report: %s/%d %v", topic, generation, hosts)
			}
			reported = true
			return nil
		})

	if !n.composeVaultNetwork(t.Context(), "topic", cfg, p) || reported {
		t.Fatal("composition failed or reported policy before application")
	}
	if !slices.Equal(cfg.Network.Allow, []string{"project.example", "shared.example", "cloud.example", "shared.example"}) {
		t.Fatalf("composed network = %v", cfg.Network.Allow)
	}
	// The guest's approved registry authorities ride the same read. They are not
	// a vault network contribution — nothing reports them applied — and only a
	// mapping approved to reach the guest is one.
	if !slices.Equal(cfg.GuestRegistries, []string{"guest.example"}) {
		t.Fatalf("guest registries = %v", cfg.GuestRegistries)
	}
	if !n.reportVaultNetwork(t.Context(), "topic", p) || !reported {
		t.Fatal("applied policy was not reported")
	}
	status.Enabled = false
	cfg.Network.Allow = []string{"shared.example"}
	if !n.composeVaultNetwork(t.Context(), "topic", cfg, p) || len(p.vaultHosts) != 0 || !slices.Equal(cfg.Network.Allow, []string{"shared.example"}) {
		t.Fatal("withdrawal removed independently approved policy")
	}
	// The agent master switch does not gate a registry mapping; an archive does.
	if !slices.Equal(cfg.GuestRegistries, []string{"guest.example"}) {
		t.Fatalf("master switch withdrew the guest's registries: %v", cfg.GuestRegistries)
	}
	status.Archived = true
	if !n.composeVaultNetwork(t.Context(), "topic", cfg, p) || cfg.GuestRegistries != nil {
		t.Fatalf("archived topic kept guest registries: %v", cfg.GuestRegistries)
	}
}

func TestNodeCloseRetiresVaultBearers(t *testing.T) {
	n := internalNode(t)
	_, cancel := context.WithCancel(t.Context())
	p := &sandboxPrep{status: prepReady, generation: 1, cancel: cancel}
	n.prep["topic"] = p
	bearer := vaultTestCredential(t, n, p, 0)
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := n.VaultProfiles(t.Context(), bearer); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("closed node still accepts bearer: %v", err)
	}
	if credential, err := n.vaultCredentialLocked(p, 0); credential != "" || !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatal("closed node minted a credential")
	}
}

// Used only while the fixture is single-threaded or already holds prepMu.
func vaultTestCredential(t *testing.T, n *Node, p *sandboxPrep, epoch uint64) string {
	t.Helper()
	credential, err := n.vaultCredentialLocked(p, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}
