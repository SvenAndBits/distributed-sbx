package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

func TestVaultRPCDoesNotHoldLifecycleLockAndDiscardsReplacedCaller(t *testing.T) {
	for _, phase := range []string{"discovery", "authorization", "issuance"} {
		for _, mutation := range []string{"replace", "rotate"} {
			t.Run(phase+"/"+mutation, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				n := &Node{prep: map[string]*sandboxPrep{
					"caller":    {status: prepReady, generation: 4, vaultOperationID: "op_old"},
					"unrelated": {status: prepReady, generation: 9},
				}}
				bearer := vaultTestCredential(t, n, n.prep["caller"], 10)
				vaultTestCredential(t, n, n.prep["unrelated"], 10)
				blocked, release := make(chan struct{}), make(chan struct{})
				releaseRPC := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseRPC)
				wait := func() error {
					close(blocked)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				var issued atomic.Int32
				source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/profiles" {
						if phase != "issuance" {
							if err := wait(); err != nil {
								http.Error(w, "cancelled", http.StatusServiceUnavailable)
								return
							}
						}
						if err := json.NewEncoder(w).Encode(vault.Status{AccessEpoch: 10, Enabled: true, Archived: phase == "discovery", Grants: []vault.Grant{{ID: "grant", Kind: vault.AgentGrant}}}); err != nil {
							t.Error(err)
						}
						return
					}
					issued.Add(1)
					if phase == "issuance" {
						if err := wait(); err != nil {
							http.Error(w, "cancelled", http.StatusServiceUnavailable)
							return
						}
					}
					if err := json.NewEncoder(w).Encode(gcp.Token{AccessToken: "must-be-discarded"}); err != nil {
						t.Error(err)
					}
				}))
				t.Cleanup(source.Close)
				get := func(ctx context.Context, path string) (*http.Response, error) {
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL+path, nil)
					if err != nil {
						return nil, err
					}
					return source.Client().Do(req)
				}
				n.UseVault(func(ctx context.Context, _ string) (vault.Status, error) {
					response, err := get(ctx, "/profiles")
					if err != nil {
						return vault.Status{}, err
					}
					defer func() {
						if err := response.Body.Close(); err != nil {
							t.Error(err)
						}
					}()
					var status vault.Status
					err = json.NewDecoder(response.Body).Decode(&status)
					return status, err
				}, func(ctx context.Context, _, _ string, epoch uint64) (gcp.Token, error) {
					if epoch != 10 {
						t.Error("issuance did not retain the caller's bound epoch")
					}
					response, err := get(ctx, "/token")
					if err != nil {
						return gcp.Token{}, err
					}
					defer func() {
						if err := response.Body.Close(); err != nil {
							t.Error(err)
						}
					}()
					var token gcp.Token
					err = json.NewDecoder(response.Body).Decode(&token)
					return token, err
				}, nil, nil, nil)

				result := make(chan error, 1)
				go func() {
					if phase == "discovery" {
						profiles, err := n.VaultProfiles(ctx, bearer)
						if profiles != nil {
							result <- errors.New("stale profiles were returned")
							return
						}
						result <- err
					} else {
						token, err := n.VaultToken(ctx, bearer, "grant")
						if token.AccessToken != "" {
							result <- errors.New("stale token was returned")
							return
						}
						result <- err
					}
				}()
				select {
				case <-blocked:
				case <-ctx.Done():
					t.Fatal("RPC did not start")
				}
				progress := make(chan error, 1)
				go func() {
					n.prepMu.Lock()
					delete(n.prep, "unrelated")
					// Soft reset replaces preparation identity without advancing generation.
					if mutation == "replace" {
						n.prep["caller"] = &sandboxPrep{status: prepReady, generation: 4, vaultOperationID: "op_new"}
					}
					_, err := n.vaultCredentialLocked(n.prep["caller"], 11)
					n.prepMu.Unlock()
					progress <- err
				}()
				select {
				case err := <-progress:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("blocked vault RPC held unrelated lifecycle/epoch rotation")
				}
				releaseRPC()
				select {
				case err := <-result:
					if !errors.Is(err, ErrVaultUnauthorized) {
						t.Fatalf("stale RPC result: %v", err)
					}
				case <-ctx.Done():
					t.Fatal("released RPC did not finish")
				}
				if phase == "authorization" && issued.Load() != 0 {
					t.Fatal("stale authorization started token issuance")
				}
				if n.prep["caller"].vaultCredential == "" {
					t.Fatal("stale archived response invalidated replacement")
				}
			})
		}
	}
}
