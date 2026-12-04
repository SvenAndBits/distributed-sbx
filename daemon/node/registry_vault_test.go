package node_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/projectimage"
)

func configuredRegistry(host string) string {
	return fmt.Sprintf("integrations:\n  registries:\n    - host: %s\n      gcp:\n        serviceAccount: image-reader@example-project.iam.gserviceaccount.com\n", host)
}

func TestRuntimeImageRequiresConfiguredVaultRegistry(t *testing.T) {
	for _, tc := range []struct {
		name, imageConfig, host, mapping string
		wantVault, deny                  bool
	}{
		{"explicit mapped", "image: registry.example/base:latest\nharnesses: [claude-code]\n", "registry.example", "registry.example", true, false},
		{"explicit unapproved", "image: registry.example/base:latest\nharnesses: [claude-code]\n", "registry.example", "registry.example", true, true},
		{"unmapped static", "image: static.example/base:latest\nharnesses: [claude-code]\n", "static.example", "other.example", false, false},
		{"default mapped", "", "ghcr.io", "ghcr.io", true, false},
		{"default unapproved", "", "ghcr.io", "ghcr.io", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := newRecordingSandbox()
			n := nodeWith(t, node.Config{})
			var calls atomic.Int32
			n.UseSandbox(manager, catalog(t), tokenFor("clone"),
				func(_ context.Context, topic, operationID, host string, requireVault bool) (node.RegistryCredential, error) {
					calls.Add(1)
					if operationID != "opn_tpc_registry" {
						t.Errorf("runtime image borrowed operation %q", operationID)
					}
					if topic != "tpc_registry" || host != tc.host || requireVault != tc.wantVault {
						t.Errorf("registry request = %s/%s requireVault=%v", topic, host, requireVault)
					}
					if requireVault && tc.deny {
						return node.RegistryCredential{}, errors.New("no approved cloud mapping")
					}
					username := "saved-static"
					if requireVault {
						username = "oauth2accesstoken"
					}
					return node.RegistryCredential{Username: username, Token: "limited", Present: true}, nil
				})
			checkout := sandboxedCheckoutWithConfig(t, tc.imageConfig+configuredRegistry(tc.mapping))
			acceptSandboxPreparation(t, n, "tpc_registry", checkout)
			if tc.deny {
				awaitPrep(t, n, "tpc_registry", "failed")
				select {
				case <-manager.prepared:
					t.Fatal("unapproved mapped image booted")
				default:
				}
			} else {
				awaitPrep(t, n, "tpc_registry", "ready")
				auth := <-manager.auths
				if auth == nil || (auth.Username == "oauth2accesstoken") != tc.wantVault {
					t.Fatal("wrong credential path reached the runtime image pull")
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("credential requests = %d; refusal must not retry with static auth", calls.Load())
			}
		})
	}
}

// queuedRegistryImages holds the build at its first phase until the test
// admits it, which is how this suite puts an operation's approval state
// where the build's credential resolution will see it.
type queuedRegistryImages struct {
	recordingImages
	queued chan struct{}
	admit  <-chan struct{}
	auths  chan []dockerbuild.Auth
}

func (*queuedRegistryImages) Available() error { return nil }

func (b *queuedRegistryImages) Digest(ctx context.Context, req projectimage.Request) (string, error) {
	close(b.queued)
	select {
	case <-b.admit:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	auths, err := req.AuthSource(ctx)
	if err != nil {
		return "", err
	}
	b.auths <- auths
	return "sha256:" + strings.Repeat("b", 64), nil
}

func TestQueuedBuildRetainsConfiguredVaultRequirement(t *testing.T) {
	for _, approved := range []bool{false, true} {
		t.Run(fmt.Sprintf("approved-after-queue=%v", approved), func(t *testing.T) {
			manager := newRecordingSandbox()
			n := nodeWith(t, node.Config{})
			var approval atomic.Bool
			var calls atomic.Int32
			n.UseSandbox(manager, catalog(t), tokenFor("clone"),
				func(_ context.Context, _, operationID, host string, requireVault bool) (node.RegistryCredential, error) {
					calls.Add(1)
					if operationID != "opn_tpc_queued_registry" {
						t.Errorf("queued auth borrowed operation %q", operationID)
					}
					if requireVault != (host == "registry.example") {
						t.Errorf("host %s requireVault=%v", host, requireVault)
					}
					if requireVault && !approval.Load() {
						return node.RegistryCredential{}, errors.New("cloud mapping not approved")
					}
					if requireVault {
						return node.RegistryCredential{Username: "oauth2accesstoken", Token: "derived", Present: true, ExpiresAt: time.Now().Add(time.Hour)}, nil
					}
					return node.RegistryCredential{Username: "saved-static", Token: "static", Present: true}, nil
				})
			admit := make(chan struct{})
			builder := &queuedRegistryImages{queued: make(chan struct{}), admit: admit, auths: make(chan []dockerbuild.Auth, 1)}
			useProjectImages(t, n, builder)
			checkout := sandboxedCheckoutWithConfig(t, "build:\n  dockerfile: .distributed/Dockerfile\n  args:\n    BASE: registry.example/base\nharnesses: [claude-code]\n"+configuredRegistry("registry.example"))
			if err := os.WriteFile(filepath.Join(checkout, ".distributed", "Dockerfile"), []byte("ARG BASE\nFROM ${BASE}\nFROM static.example/base\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			acceptSandboxPreparation(t, n, "tpc_queued_registry", checkout)
			select {
			case <-builder.queued:
			case <-time.After(callBudget):
				t.Fatal("build did not reach the queue")
			}
			if calls.Load() != 0 {
				t.Fatal("registry credentials were fetched before queue admission")
			}
			approval.Store(approved)
			close(admit)
			if !approved {
				awaitPrep(t, n, "tpc_queued_registry", "failed")
				if calls.Load() != 1 {
					t.Fatal("unapproved mapping retried as static auth")
				}
				select {
				case <-manager.prepared:
					t.Fatal("unapproved build booted")
				default:
				}
				return
			}
			awaitPrep(t, n, "tpc_queued_registry", "ready")
			auths := <-builder.auths
			if len(auths) != 2 || auths[0].Host != "registry.example" || auths[0].Username != "oauth2accesstoken" || auths[1].Host != "static.example" || auths[1].Username != "saved-static" {
				t.Fatal("queued build did not resolve mapped cloud and unmapped static auth separately")
			}
		})
	}
}
