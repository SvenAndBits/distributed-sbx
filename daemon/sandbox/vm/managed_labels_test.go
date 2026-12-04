package vm

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestManagedRootLabelsRetainAppliedStateAndUncleanEvidence(t *testing.T) {
	command := protocol.SandboxStorageCommand{WorkingIdentity: "working", VolumeIdentity: "retained", VolumeIncarnation: 2, Settings: protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{RootBytes: 8 << 30, WorkingBytes: 32 << 30, VolumeBytes: 8 << 30}}}
	labels, err := managedLabels(command, true)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := parseManagedLabels(labels)
	if err != nil {
		t.Fatal(err)
	}
	if metadata == nil || metadata.Command != command || !metadata.Unclean {
		t.Fatalf("lost root association: %+v", metadata)
	}
	if _, err := parseManagedLabels(map[string]string{managedMetadataLabel: "truncated"}); err == nil {
		t.Fatal("corrupt association accepted")
	}
	metadata, err = parseManagedLabels(nil)
	if err != nil || metadata != nil {
		t.Fatalf("unmanaged image labeled managed: %+v %v", metadata, err)
	}
}

func TestManagedDiskIdentityFencesGenerationAndVolumeIncarnation(t *testing.T) {
	const topic = "topic-one"
	command := protocol.SandboxStorageCommand{WorkingIdentity: protocol.DockerWorkingResourceIdentity(topic, 2), VolumeIdentity: protocol.DockerVolumeResourceIdentity(topic, 1), VolumeIncarnation: 1}
	if err := validateManagedIdentity(topic, 2, command); err != nil {
		t.Fatal(err)
	}
	if err := validateManagedIdentity(topic, 3, command); err == nil {
		t.Fatal("old generation attached working disk to new root")
	}
	command.WorkingIdentity = protocol.DockerWorkingResourceIdentity(topic, 3)
	if err := validateManagedIdentity(topic, 3, command); err != nil {
		t.Fatalf("recreate lost retained volume: %v", err)
	}
	command.VolumeIncarnation = 2
	if err := validateManagedIdentity(topic, 3, command); err == nil {
		t.Fatal("purged incarnation accepted former volume identity")
	}
	command.VolumeIdentity = protocol.DockerVolumeResourceIdentity(topic, 2)
	if err := validateManagedIdentity(topic, 3, command); err != nil {
		t.Fatal(err)
	}
	if err := validateManagedIdentity("another-topic", 3, command); err == nil {
		t.Fatal("cross-topic attachment accepted")
	}
}

// The boot's own record of which secrets it registered as minted: names only,
// and an absent label is "unknown", never "none".
func TestMintedSecretsLabelRoundTrip(t *testing.T) {
	t.Parallel()

	labels, err := mintedSecretsLabels([]string{"NPM_TOKEN", "PYPI_TOKEN"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(labels[mintedSecretsLabel], "ya29") {
		t.Fatalf("label = %q, want names alone", labels[mintedSecretsLabel])
	}
	names, recorded, err := parseMintedSecretsLabel(labels)
	if err != nil || !recorded || !slices.Equal(names, []string{"NPM_TOKEN", "PYPI_TOKEN"}) {
		t.Fatalf("names = %v, recorded = %v, err = %v", names, recorded, err)
	}
	// A boot that registered none said so, and is not the same answer as a
	// boot that recorded nothing at all.
	empty, err := mintedSecretsLabels(nil)
	if err != nil {
		t.Fatal(err)
	}
	if names, recorded, err := parseMintedSecretsLabel(empty); err != nil || !recorded || len(names) != 0 {
		t.Fatalf("empty label = %v, %v, %v", names, recorded, err)
	}
	if names, recorded, err := parseMintedSecretsLabel(map[string]string{}); err != nil || recorded || names != nil {
		t.Fatalf("absent label = %v, %v, %v", names, recorded, err)
	}
	if _, _, err := parseMintedSecretsLabel(map[string]string{mintedSecretsLabel: "{"}); err == nil {
		t.Fatal("a damaged label must not read as an empty set")
	}
}

// A name the project no longer declares is not registered on the VM: the boot
// registers exactly what `secrets.allow` holds.
func TestUndeclaredSecretsAreNotRegistered(t *testing.T) {
	t.Parallel()

	secrets, err := NewStaticSecrets("tpc_1", map[string][]string{
		"NPM_TOKEN": {"europe-npm.pkg.dev:443"},
	}, map[string]string{"NPM_TOKEN": "value", "WITHDRAWN_TOKEN": "stale"})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		names = append(names, secret.envVar)
	}
	if !slices.Equal(names, []string{"NPM_TOKEN"}) {
		t.Fatalf("registered = %v, want only the declared name", names)
	}
}

// A label write replaces the storage association and carries everything else a
// boot recorded, so the unclean-shutdown record cannot drop the names the boot
// registered as minted.
func TestAnUncleanShutdownKeepsTheBootsOtherLabels(t *testing.T) {
	t.Parallel()

	command := protocol.SandboxStorageCommand{
		WorkingIdentity: "working", VolumeIdentity: "retained", VolumeIncarnation: 2,
	}
	boot, err := managedLabels(command, false)
	if err != nil {
		t.Fatal(err)
	}
	minted, err := mintedSecretsLabels([]string{"NPM_TOKEN"})
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(boot, minted)

	written, err := withManagedLabels(boot, command, true)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := parseManagedLabels(written)
	if err != nil || metadata == nil || !metadata.Unclean {
		t.Fatalf("the unclean fact was not written: %+v, %v", metadata, err)
	}
	names, recorded, err := parseMintedSecretsLabel(written)
	if err != nil || !recorded || !slices.Equal(names, []string{"NPM_TOKEN"}) {
		t.Fatalf("the boot's minted record = %v, %v, %v", names, recorded, err)
	}
	// The caller's own map is not the one that was written.
	if marked, _ := parseManagedLabels(boot); marked != nil && marked.Unclean {
		t.Fatal("the label write changed the labels it was given")
	}
}
