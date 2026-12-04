package sandbox

import (
	"bytes"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"go.yaml.in/yaml/v4"
)

func TestCompanionFingerprintPreservesOldHashAndIncludesPathBytes(t *testing.T) {
	raw := []byte("build: {dockerfile: build/Recipe}\nharnesses: [claude-code]\n")
	old, err := RuntimeConfigHash(raw)
	if err != nil {
		t.Fatal(err)
	}
	unchanged, err := EffectiveRuntimeConfigHash(raw, nil)
	if err != nil || unchanged != old {
		t.Fatalf("old fingerprint changed: %s %s %v", old, unchanged, err)
	}
	first, err := EffectiveRuntimeConfigHash(raw, &protocol.SandboxDockerfile{Path: "build/Recipe", Bytes: []byte("FROM alpine\n")})
	if err != nil || first == old {
		t.Fatalf("companion fingerprint: %s %v", first, err)
	}
	for _, recipe := range []*protocol.SandboxDockerfile{{Path: "other/Recipe", Bytes: []byte("FROM alpine\n")}, {Path: "build/Recipe", Bytes: []byte("FROM debian\n")}} {
		hash, err := EffectiveRuntimeConfigHash(raw, recipe)
		if err != nil || hash == first {
			t.Fatalf("recipe change not fingerprinted: %s %v", hash, err)
		}
	}
}

// A default-image configuration declares no harness, composes no login, and
// its effective stamp round-trips through Restart with the same bytes and
// fingerprint. An absent and an empty list are the same declaration.
func TestAppliedDefaultConfigKeepsNoHarnessCanonicalBytesAndHashes(t *testing.T) {
	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	validated, err := Compose(nil, []byte("network: {allow: [api.example.com]}"), catalog)
	if err != nil {
		t.Fatal(err)
	}
	if len(validated.Harnesses) != 0 || len(validated.Secrets.Services) != 0 {
		t.Fatalf("default configuration harnesses = %v, services = %v; want none", validated.Harnesses, validated.Secrets.Services)
	}
	stamp, err := yaml.Marshal(validated)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stamp, []byte("harnesses: []")) {
		t.Fatal("fixture does not reproduce the canonical empty harness list")
	}
	before, err := RuntimeConfigHash(stamp)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := Decode(stamp)
	if err != nil {
		t.Fatal(err)
	}
	reused, err := ComposeRetainingBuild(nil, []byte("network: {allow: [api.example.com]}"), catalog, applied)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(reused)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stamp, encoded) {
		t.Fatal("applied reuse changed canonical configuration bytes")
	}
	after, err := EffectiveRuntimeConfigHash(encoded, nil)
	if err != nil || before != after {
		t.Fatalf("fingerprint changed: %s -> %s, %v", before, after, err)
	}
	empty, err := Compose(nil, []byte("harnesses: []\nnetwork: {allow: [api.example.com]}"), catalog)
	if err != nil {
		t.Fatalf("explicit empty harness list: %v", err)
	}
	if len(empty.Secrets.Services) != 0 {
		t.Fatalf("explicit empty harness list selected %v", empty.Secrets.Services)
	}
	same, err := SameBuildDeclaration(&protocol.EffectiveSandboxConfig{YAML: []byte("network: {}")}, &protocol.EffectiveSandboxConfig{YAML: []byte("harnesses: []")})
	if err != nil || !same {
		t.Fatalf("absent and empty harness lists differ as build declarations: %v", err)
	}
}

func TestComposeRetainsCompleteBuildBeforeValidation(t *testing.T) {
	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	applied, err := Decode([]byte("image: old:1\nbuild: {dockerfile: old/Recipe, target: old, args: {VERSION: old}}\nharnesses: [claude-code]\n"))
	if err != nil {
		t.Fatal(err)
	}
	// Invalid desired immutable declarations cannot block Restart, which retains
	// the old image and build. Current runtime declarations still validate.
	current := []byte("image: new:2\nbuild: {dockerfile: ../invalid}\nharnesses: [unknown]\nnetwork: {allow: [runtime.example.com]}\n")
	cfg, err := ComposeRetainingBuild(nil, current, catalog, applied)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	old, err := yaml.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}
	same, err := SameBuildDeclaration(&protocol.EffectiveSandboxConfig{YAML: old}, &protocol.EffectiveSandboxConfig{YAML: encoded})
	if err != nil || !same {
		t.Fatalf("retained build mismatch: %+v, %v", cfg.Build, err)
	}
	if len(cfg.Network.Allow) == 0 || cfg.Network.Allow[0] != "runtime.example.com" {
		t.Fatalf("runtime edits lost: %+v", cfg.Network)
	}
}
