package sandbox

import (
	"bytes"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/protocol"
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

func TestAppliedDefaultHarnessSemanticsKeepCanonicalBytesAndHashes(t *testing.T) {
	catalog, err := DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	validated, err := Compose(nil, []byte("network: {allow: [api.example.com]}"), catalog)
	if err != nil {
		t.Fatal(err)
	}
	if validated.Harnesses != nil {
		t.Fatal("implicit default declaration was not nil")
	}
	stamp, err := yaml.Marshal(validated)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(stamp, []byte("harnesses: []")) {
		t.Fatal("fixture does not reproduce canonical nil/list ambiguity")
	}
	before, err := RuntimeConfigHash(stamp)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := Decode(stamp)
	if err != nil || ordinary.Harnesses == nil {
		t.Fatalf("ordinary decoding unexpectedly normalized empty list: %+v, %v", ordinary, err)
	}
	applied, err := DecodeAppliedConfig(stamp)
	if err != nil || applied.Harnesses != nil {
		t.Fatalf("applied semantics = %+v, %v", applied, err)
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
		t.Fatal("Applied reuse changed canonical configuration bytes")
	}
	after, err := EffectiveRuntimeConfigHash(encoded, nil)
	if err != nil || before != after {
		t.Fatalf("prefeature fingerprint changed: %s -> %s, %v", before, after, err)
	}
	if _, err := Compose(nil, []byte("harnesses: []"), catalog); err == nil {
		t.Fatal("desired explicit empty harness list was accepted")
	}
	custom, err := DecodeAppliedConfig([]byte("image: custom:1\nharnesses: []"))
	if err != nil {
		t.Fatal(err)
	}
	if custom.Harnesses == nil {
		t.Fatal("custom-image empty list was normalized")
	}
	if _, err := ComposeRetainingBuild(nil, []byte("network: {}"), catalog, custom); err == nil {
		t.Fatal("invalid custom-image applied declaration was accepted")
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
