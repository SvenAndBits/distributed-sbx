package node

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

func TestVaultCallerCannotUpgradeEpochWhenArchiveRacesMint(t *testing.T) {
	p := &sandboxPrep{status: prepReady, generation: 1}
	n := &Node{prep: map[string]*sandboxPrep{"topic": p}}
	currentEpoch := uint64(6)
	archiveDuringMint := true
	var receivedEpoch uint64
	n.UseVault(func(context.Context, string) (vault.Status, error) {
		return vault.Status{AccessEpoch: currentEpoch, Enabled: true, Grants: []vault.Grant{{ID: "grant", Kind: vault.AgentGrant}}}, nil
	}, func(_ context.Context, _, _ string, boundEpoch uint64) (gcp.Token, error) {
		receivedEpoch = boundEpoch
		if archiveDuringMint {

			currentEpoch++
			archiveDuringMint = false
		}
		if boundEpoch != currentEpoch {
			return gcp.Token{}, errors.New("stale access epoch")
		}
		return gcp.Token{AccessToken: "derived"}, nil
	}, nil, nil, nil)

	launch := func() string {
		t.Helper()
		epoch, err := n.vaultLaunchEpoch(t.Context(), "topic")
		if err != nil {
			t.Fatal(err)
		}
		return vaultTestCredential(t, n, p, epoch)
	}
	old := launch()
	if token, err := n.VaultToken(t.Context(), old, "grant"); err == nil || token.AccessToken != "" {
		t.Fatal("archive race delivered a token")
	}
	if receivedEpoch != 6 || p.vaultAccessEpoch != 6 || p.vaultCredential != old {
		t.Fatal("old caller was silently upgraded to the broker's current epoch")
	}
	if profiles, err := n.VaultProfiles(t.Context(), old); !errors.Is(err, ErrVaultUnauthorized) || profiles != nil {
		t.Fatalf("post-archive discovery: %+v, %v", profiles, err)
	}
	if p.vaultCredential != "" {
		t.Fatal("stale discovery issued a replacement bearer")
	}
	fresh := launch()
	if fresh == old || p.vaultAccessEpoch != 7 {
		t.Fatal("fresh launch did not bind the new access epoch")
	}
	if _, err := n.VaultToken(t.Context(), old, "grant"); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("old bearer survived fresh launch: %v", err)
	}
	if token, err := n.VaultToken(t.Context(), fresh, "grant"); err != nil || token.AccessToken == "" || receivedEpoch != 7 {
		t.Fatalf("fresh epoch issuance: %v, epoch %d", err, receivedEpoch)
	}
}

func TestVaultLaunchObservationDoesNotBlockLifecycleOrRollBackEpoch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p := &sandboxPrep{status: prepReady, generation: 1}
	n := &Node{prep: map[string]*sandboxPrep{"topic": p, "unrelated": {status: prepReady}}}
	blocked, release := make(chan struct{}), make(chan struct{})
	releaseRPC := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseRPC)
	var calls atomic.Int32
	n.UseVault(func(ctx context.Context, _ string) (vault.Status, error) {
		if calls.Add(1) == 1 {
			close(blocked)
			select {
			case <-release:
			case <-ctx.Done():
				return vault.Status{}, ctx.Err()
			}
			return vault.Status{AccessEpoch: 3}, nil
		}
		return vault.Status{AccessEpoch: 4}, nil
	}, nil, nil, nil, nil)

	type observation struct {
		epoch uint64
		err   error
	}
	first := make(chan observation, 1)
	go func() { epoch, err := n.vaultLaunchEpoch(ctx, "topic"); first <- observation{epoch, err} }()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("launch did not reach the status source")
	}
	progress := make(chan struct{})
	go func() {
		n.prepMu.Lock()
		delete(n.prep, "unrelated")
		n.prepMu.Unlock()
		close(progress)
	}()
	select {
	case <-progress:
	case <-ctx.Done():
		t.Fatal("launch status fetch held the lifecycle lock")
	}
	epoch, err := n.vaultLaunchEpoch(ctx, "topic")
	if err != nil {
		t.Fatal(err)
	}
	fresh := vaultTestCredential(t, n, p, epoch)
	releaseRPC()
	older := <-first
	if older.err != nil || older.epoch != 3 {
		t.Fatalf("older observation: %+v", older)
	}
	if token, err := n.vaultCredentialLocked(p, older.epoch); token != "" || !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatal("late launch rolled back the observed epoch")
	}
	if p.vaultCredential != fresh || p.vaultAccessEpoch != 4 {
		t.Fatal("late launch changed the current bearer")
	}
}
