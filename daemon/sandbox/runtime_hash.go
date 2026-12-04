package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"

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
		// HarnessesDeclared is always true. It once told an absent harness
		// list from an empty one; both now mean no harness. Every effective
		// stamp hubd hashes is yaml.Marshal output, which writes
		// `harnesses: []` for an absent list, so each recorded fingerprint was
		// taken with true, and a constant keeps the field out of any drift.
		// A default-image topic from before the agentless image still shows
		// drift until it restarts: its stamp lists the brokered logins of
		// both harnesses under secrets.services, and the composition no longer
		// adds them.
		HarnessesDeclared bool `yaml:"harnessesDeclared"`
	}{Config: config, HarnessesDeclared: true})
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

// SameBuildDeclaration compares declared inputs, including source selection.
// An absent and an empty harness list are the same declaration.
func SameBuildDeclaration(left, right *protocol.EffectiveSandboxConfig) (bool, error) {
	a, err := Decode(left.YAML)
	if err != nil {
		return false, err
	}
	b, err := Decode(right.YAML)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(a.Image, b.Image) && reflect.DeepEqual(a.Build, b.Build) && slices.Equal(a.Harnesses, b.Harnesses) && reflect.DeepEqual(left.Dockerfile, right.Dockerfile), nil
}
