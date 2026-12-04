package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const managedMetadataLabel = "distributed.storage.v1"

func validateManagedIdentity(topic string, generation uint64, command protocol.SandboxStorageCommand) error {
	// The caller owns lifecycle custody; reject any command naming another disk owner.
	if command.WorkingIdentity != protocol.DockerWorkingResourceIdentity(topic, generation) || command.VolumeIdentity != protocol.DockerVolumeResourceIdentity(topic, command.VolumeIncarnation) || command.VolumeIncarnation == 0 {
		return errors.New("managed storage command has unrelated disk identities")
	}
	return nil
}

type managedRootMetadata struct {
	Command protocol.SandboxStorageCommand `json:"command"`
	Unclean bool                           `json:"unclean,omitempty"`
}

func managedLabels(command protocol.SandboxStorageCommand, unclean bool) (map[string]string, error) {
	data, err := json.Marshal(managedRootMetadata{Command: command, Unclean: unclean})
	if err != nil {
		return nil, fmt.Errorf("encode root storage association: %w", err)
	}
	return map[string]string{managedMetadataLabel: string(data)}, nil
}

// withManagedLabels is every label a boot left, with the storage association
// replaced. A label write that composed only the association would decide, at
// the write, that nothing else a boot recorded matters — and the minted-secret
// record is exactly such a thing.
func withManagedLabels(
	labels map[string]string, command protocol.SandboxStorageCommand, unclean bool,
) (map[string]string, error) {
	managed, err := managedLabels(command, unclean)
	if err != nil {
		return nil, err
	}
	written := make(map[string]string, len(labels)+len(managed))
	maps.Copy(written, labels)
	maps.Copy(written, managed)
	return written, nil
}

func parseManagedLabels(labels map[string]string) (*managedRootMetadata, error) {
	data, present := labels[managedMetadataLabel]
	if !present {
		return nil, nil
	}
	var metadata managedRootMetadata
	if err := json.Unmarshal([]byte(data), &metadata); err != nil {
		return nil, fmt.Errorf("read root storage association: %w", err)
	}
	return &metadata, nil
}

// mintedSecretsLabel records which minted secrets a boot registered, by name.
// Only names: a value lives in the runtime and nowhere else, and a label is
// readable by anything that can read the sandbox.
//
// The node re-attaches to a VM it did not boot after a restart, and the set of
// names it may rotate is a property of that boot, not of the hub's approvals —
// an approval added since is not registered, and a modification naming it would
// fail. The runtime carries the boot's own record across the node's restart.
const mintedSecretsLabel = "distributed.secrets.v1"

type mintedSecretsRecord struct {
	Minted []string `json:"minted"`
}

func mintedSecretsLabels(names []string) (map[string]string, error) {
	if names == nil {
		names = []string{}
	}
	data, err := json.Marshal(mintedSecretsRecord{Minted: names})
	if err != nil {
		return nil, fmt.Errorf("encode registered minted secrets: %w", err)
	}
	return map[string]string{mintedSecretsLabel: string(data)}, nil
}

// parseMintedSecretsLabel answers the names and whether the boot recorded any
// at all. A sandbox booted by a node that did not write the label is not a
// sandbox with no minted secrets — it is one whose registered set is unknown,
// and the caller must not guess.
func parseMintedSecretsLabel(labels map[string]string) ([]string, bool, error) {
	data, present := labels[mintedSecretsLabel]
	if !present {
		return nil, false, nil
	}
	var record mintedSecretsRecord
	if err := json.Unmarshal([]byte(data), &record); err != nil {
		return nil, false, fmt.Errorf("read registered minted secrets: %w", err)
	}
	return record.Minted, true, nil
}
