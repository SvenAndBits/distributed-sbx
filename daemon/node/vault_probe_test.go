package node_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func probeStamp(t *testing.T, checkout string) *protocol.EffectiveSandboxConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(checkout, ".distributed", "sandbox.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return &protocol.EffectiveSandboxConfig{YAML: raw}
}

func TestVaultProbeReportsDeclarationsAndResolvedBuildHosts(t *testing.T) {
	n := nodeWith(t, node.Config{})
	n.UseSandbox(newRecordingSandbox(), catalog(t), tokenFor("clone"), registryFor("registry"))
	checkout := sandboxedCheckoutWithConfig(t, `
image: image.example/project:latest
build:
  dockerfile: .distributed/Dockerfile
harnesses: [claude-code]
integrations:
  profiles:
    staging:
      gcp:
        serviceAccount: staging-reader@example-project.iam.gserviceaccount.com
      network:
        allow: [storage.googleapis.com]
  registries:
    - host: base.example
      gcp:
        serviceAccount: image-reader@example-project.iam.gserviceaccount.com
`)
	if err := os.WriteFile(filepath.Join(checkout, ".distributed", "Dockerfile"), []byte("ARG BASE=base.example/tool:latest\nFROM ${BASE}\nCOPY --from=external.example/helper /bin /bin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stamp := probeStamp(t, checkout)
	probe, err := n.ProbeSandbox(t.Context(), checkout, stamp)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(probe.RegistryHosts, []string{"base.example", "external.example", "image.example"}) {
		t.Fatalf("required registries = %v", probe.RegistryHosts)
	}
	if probe.RegistryDiscovery == nil || probe.RegistryDiscovery.Mode != "combined" || probe.RegistryDiscovery.Image != "image.example/project:latest" || probe.RegistryDiscovery.Dockerfile != ".distributed/Dockerfile" {
		t.Fatalf("combined discovery context = %+v", probe.RegistryDiscovery)
	}
	if len(probe.RegistryDiscovery.Diagnostics) != 1 || probe.RegistryDiscovery.Diagnostics[0].Severity != "info" {
		t.Fatalf("ordinary scan should only carry informational limits: %+v", probe.RegistryDiscovery.Diagnostics)
	}
	if len(probe.Integrations.Profiles) != 1 || len(probe.Integrations.Registries) != 1 {
		t.Fatalf("probe omitted public integration declarations: %+v", probe.Integrations)
	}
	if err := os.Remove(filepath.Join(checkout, ".distributed", "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	if failed, err := n.ProbeSandbox(t.Context(), checkout, stamp); err == nil || failed.RegistryDiscovery != nil || failed.RegistryHosts != nil {
		t.Fatal("missing build input was silently reported as no registry dependencies")
	}
}

func TestVaultProbeDiscoveryModes(t *testing.T) {
	for _, tc := range []struct {
		name, config, mode, image string
		hosts                     []string
	}{
		{name: "default image", config: "# default image\n", mode: "image", hosts: []string{"ghcr.io"}},
		{name: "selected image", config: "image: image.example/project:latest\nharnesses: [claude-code]\n", mode: "image", image: "image.example/project:latest", hosts: []string{"image.example"}},
		{name: "Dockerfile only", config: "build:\n  dockerfile: .distributed/Dockerfile\nharnesses: [claude-code]\n", mode: "dockerfile", hosts: []string{"base.example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := nodeWith(t, node.Config{})
			n.UseSandbox(newRecordingSandbox(), catalog(t), tokenFor("clone"), registryFor("registry"))
			checkout := sandboxedCheckoutWithConfig(t, tc.config)
			if tc.mode == "dockerfile" {
				if err := os.WriteFile(filepath.Join(checkout, ".distributed", "Dockerfile"), []byte("FROM base.example/base\nARG LOCAL\nFROM $LOCAL\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			probe, err := n.ProbeSandbox(t.Context(), checkout, probeStamp(t, checkout))
			if err != nil {
				t.Fatal(err)
			}
			report := probe.RegistryDiscovery
			if report == nil || report.Mode != tc.mode || !slices.Equal(probe.RegistryHosts, tc.hosts) {
				t.Fatalf("discovery = %+v, hosts = %v", report, probe.RegistryHosts)
			}
			if tc.mode == "image" {
				if report.Image == "" || (tc.image != "" && report.Image != tc.image) || report.Dockerfile != "" || report.Diagnostics == nil || len(report.Diagnostics) != 0 {
					t.Fatalf("image discovery = %+v", report)
				}
			} else if report.Image != "" || report.Dockerfile != ".distributed/Dockerfile" || len(report.Diagnostics) != 2 || report.Diagnostics[1].Code != "undeclared_arg" {
				t.Fatalf("Dockerfile discovery = %+v", report)
			}
		})
	}
}
