package node

import (
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func TestVaultRegistryRequirementMatchesCanonicalExactAuthority(t *testing.T) {
	cfg := &sandbox.Config{Integrations: vault.Config{Registries: []vault.Registry{{Host: "registry.example:00443"}}}}
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"registry.example:443", true},
		{"REGISTRY.EXAMPLE:443", true},
		{"registry.example:000443", true},
		{"registry.example", false},
		{"registry.example:444", false},
		{"other.registry.example:443", false},
		{"localhost:443", false},
		{"127.0.0.1:443", false},
		{"[::1]:443", false},
	} {
		got, err := registryRequiresVault(cfg, tc.host)
		if err != nil || got != tc.want {
			t.Errorf("host %s: requireVault=%v, err=%v", tc.host, got, err)
		}
	}
	// Validate all mappings even when the request is static-only or an earlier
	// entry already matches. Neither case can hide a broken configured mapping.
	cfg.Integrations.Registries = append(cfg.Integrations.Registries, vault.Registry{Host: ".registry.example"})
	for _, host := range []string{"registry.example:443", "registry.example", "localhost:443", "127.0.0.1:443", "[::1]:443"} {
		if _, err := registryRequiresVault(cfg, host); err == nil {
			t.Errorf("request %s concealed invalid configured mapping", host)
		}
	}
}

// A mapping and a pull may each spell Docker Hub by a different one of its
// names, and the pull still needs the mapping's approval.
func TestVaultRegistryRequirementCollapsesDockerHubNames(t *testing.T) {
	names := []string{"docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com"}
	for _, mapped := range names {
		cfg := &sandbox.Config{Integrations: vault.Config{Registries: []vault.Registry{{Host: mapped}}}}
		for _, asked := range names {
			got, err := registryRequiresVault(cfg, asked)
			if err != nil || !got {
				t.Errorf("mapping %s, pull %s: requireVault=%v, err=%v", mapped, asked, got, err)
			}
		}
		if got, err := registryRequiresVault(cfg, "europe-docker.pkg.dev"); err != nil || got {
			t.Errorf("mapping %s must not claim another registry: %v, %v", mapped, got, err)
		}
	}
}
