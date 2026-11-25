package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/SvenAndBits/distributed-sbx/protocol"

	"go.yaml.in/yaml/v4"
)

// RuntimeConfigHash fingerprints configuration that can affect a VM. Byte
// provenance is retained separately; silence never changes VM configuration.
func RuntimeConfigHash(raw []byte) (string, error) {
	config, err := Decode(raw)
	if err != nil {
		return "", err
	}
	// Hash exactly what the production decoder consumes: it resolves merges,
	// ignores overridden aliases, and preserves scalar spelling in string fields.
	// Expression.MarshalYAML preserves the only private project-config state.
	config.Network.Silence = nil
	encoded, err := yaml.Marshal(struct {
		Config *Config `yaml:"config"`
		// yaml.Marshal encodes nil and empty slices alike. Unlike the other
		// collections, an empty harness list is refused while nil selects defaults.
		// Effective stamps historically serialize implicit defaults as []; keep
		// their hashes unchanged. DecodeAppliedConfig restores trusted semantics
		// for composition without changing or reinterpreting the stamp's bytes.
		HarnessesDeclared bool `yaml:"harnessesDeclared"`
	}{Config: config, HarnessesDeclared: config.Harnesses != nil})
	if err != nil {
		return "", fmt.Errorf("encode runtime configuration: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return "v1:" + hex.EncodeToString(sum[:]), nil
}

// EffectiveRuntimeConfigHash preserves the original fingerprint without a companion.
func EffectiveRuntimeConfigHash(raw []byte, recipe *protocol.SandboxDockerfile) (string, error) {
	base, err := RuntimeConfigHash(raw)
	if err != nil || recipe == nil {
		return base, err
	}
	encoded, err := json.Marshal(struct {
		Config string                      `json:"config"`
		Recipe *protocol.SandboxDockerfile `json:"recipe"`
	}{base, recipe})
	if err != nil {
		return "", fmt.Errorf("encode companion fingerprint: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return "v2:" + hex.EncodeToString(sum[:]), nil
}

// SameBuildDeclaration compares declared inputs, including source selection and
// the distinction between default harnesses and an explicitly declared list.
func SameBuildDeclaration(left, right *protocol.EffectiveSandboxConfig) (bool, error) {
	a, err := Decode(left.YAML)
	if err != nil {
		return false, err
	}
	b, err := Decode(right.YAML)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(a.Image, b.Image) && reflect.DeepEqual(a.Build, b.Build) && reflect.DeepEqual(a.Harnesses, b.Harnesses) && reflect.DeepEqual(left.Dockerfile, right.Dockerfile), nil
}
