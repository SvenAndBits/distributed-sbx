package node_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestProbeUsesCompanionRecipeWithoutLocalFile(t *testing.T) {
	n := nodeWith(t, node.Config{})
	n.UseSandbox(newRecordingSandbox(), catalog(t), tokenFor("clone"), registryFor("registry"))
	checkout := t.TempDir()
	stamp := &protocol.EffectiveSandboxConfig{
		YAML:       []byte("build:\n  dockerfile: recipes/Buildfile\nharnesses: [claude-code]\n"),
		Dockerfile: &protocol.SandboxDockerfile{Path: "recipes/Buildfile", Bytes: []byte("FROM companion.example/base\n")},
	}
	for _, local := range []bool{false, true} {
		if local {
			if err := os.MkdirAll(filepath.Join(checkout, "recipes"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(checkout, "recipes", "Buildfile"), []byte("FROM local.example/base\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		probe, err := n.ProbeSandbox(t.Context(), checkout, stamp)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(probe.RegistryHosts, []string{"companion.example"}) {
			t.Fatalf("registry scan selected local recipe: %v", probe.RegistryHosts)
		}
	}
	stamp.Dockerfile.Path = "other/Dockerfile"
	if _, err := n.ProbeSandbox(t.Context(), checkout, stamp); err == nil {
		t.Fatal("mismatched companion path accepted")
	}
	stamp.Dockerfile.Path = "recipes/Buildfile"
	stamp.Dockerfile.Bytes = nil
	if _, err := n.ProbeSandbox(t.Context(), checkout, stamp); err == nil {
		t.Fatal("empty selected companion fell back to local recipe")
	}
	stamp.Dockerfile.Bytes = make([]byte, (64<<10)+1)
	if _, err := n.ProbeSandbox(t.Context(), checkout, stamp); err == nil {
		t.Fatal("oversized companion accepted")
	}
	stamp.YAML = []byte("image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n")
	stamp.Dockerfile.Bytes = []byte("FROM scratch\n")
	if _, err := n.ProbeSandbox(t.Context(), checkout, stamp); err == nil {
		t.Fatal("companion without build declaration accepted")
	}
}
