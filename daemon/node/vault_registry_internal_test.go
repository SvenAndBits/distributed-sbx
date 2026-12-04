package node

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// The guest credential helper's authority: its bearer names the topic, the host
// it was asked about names the mapping, and only a mapping the operator
// approved for the guest answers. A build mapping without guest access is the
// node's to use and not the guest's, which is the whole point of the flag.
func TestGuestRegistryTokenAnswersOnlyGuestApprovedMappings(t *testing.T) {
	n := &Node{prep: map[string]*sandboxPrep{}}
	p := &sandboxPrep{status: prepReady, generation: 1}
	n.prep["mine"] = p
	bearer := vaultTestCredential(t, n, p, 0)

	status := vault.Status{Enabled: true, Grants: []vault.Grant{
		{ID: "guest", Kind: vault.BuildGrant, Host: "europe-docker.pkg.dev", Guest: true},
		{ID: "node-only", Kind: vault.BuildGrant, Host: "us-docker.pkg.dev"},
		{ID: "retired", Kind: vault.BuildGrant, Host: "old.pkg.dev", Guest: true, Retired: true},
		{ID: "agent", Kind: vault.AgentGrant, Name: "dev"},
	}}
	var asked string
	var refuse error
	n.UseVault(
		func(context.Context, string) (vault.Status, error) { return status, nil }, nil, nil,
		func(_ context.Context, topic, host string, epoch uint64) (gcp.Token, error) {
			if topic != "mine" || epoch != 0 {
				t.Errorf("wrong minting authority: %s@%d", topic, epoch)
			}
			asked = host
			if refuse != nil {
				return gcp.Token{}, refuse
			}
			return gcp.Token{AccessToken: "derived", ExpiresAt: time.Now().Add(time.Hour)}, nil
		}, nil,
	)

	// The guest's spelling is canonicalized before anything resolves a mapping.
	token, err := n.VaultRegistryToken(t.Context(), bearer, "EUROPE-DOCKER.PKG.DEV:0443")
	if err == nil || asked != "" {
		t.Fatalf("a port the mapping does not carry resolved: %v, asked %q", err, asked)
	}
	if token, err = n.VaultRegistryToken(t.Context(), bearer, "EUROPE-DOCKER.PKG.DEV"); err != nil ||
		token.AccessToken != "derived" || asked != "europe-docker.pkg.dev" {
		t.Fatalf("approved pull = %+v, %v; asked %q", token, err, asked)
	}

	for _, host := range []string{"us-docker.pkg.dev", "old.pkg.dev", "ghcr.io", ".pkg.dev", "127.0.0.1"} {
		if _, err := n.VaultRegistryToken(t.Context(), bearer, host); !errors.Is(err, ErrVaultDenied) {
			t.Fatalf("host %s: %v, want denied", host, err)
		}
	}
	for _, bad := range []string{"", "hub-token", "vlt_other"} {
		if _, err := n.VaultRegistryToken(t.Context(), bad, "europe-docker.pkg.dev"); !errors.Is(err, ErrVaultUnauthorized) {
			t.Fatalf("foreign bearer: %v", err)
		}
	}

	// The master switch gates agents, not a separately approved mapping.
	status.Enabled = false
	if _, err := n.VaultRegistryToken(t.Context(), bearer, "europe-docker.pkg.dev"); err != nil {
		t.Fatalf("master switch gated a registry mapping: %v", err)
	}
	status.Enabled = true

	// The hub's two refusals are told apart by their kind, never by their words:
	// a withdrawal denies so the helper answers "no credentials", and anything
	// else is unavailable so the guest sees a node it should ask again.
	refuse = vault.ErrRegistryWithdrawn
	if _, err := n.VaultRegistryToken(t.Context(), bearer, "europe-docker.pkg.dev"); !errors.Is(err, ErrVaultDenied) {
		t.Fatalf("withdrawn mapping: %v", err)
	}
	refuse = errors.New("the hub could not reach Google")
	if _, err := n.VaultRegistryToken(t.Context(), bearer, "europe-docker.pkg.dev"); !errors.Is(err, ErrVaultUnavailable) {
		t.Fatalf("transient refusal: %v", err)
	}
	refuse = nil

	// An archive the node never observed ends the bearer, here as everywhere.
	status.AccessEpoch++
	if _, err := n.VaultRegistryToken(t.Context(), bearer, "europe-docker.pkg.dev"); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("stale epoch: %v", err)
	}
}
