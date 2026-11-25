//go:build sandboxvm

package vm

import (
	"context"
	"encoding/json"
	"fmt"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

func (m *Manager) rootMetadata(ctx context.Context, topic string, generation uint64) (*managedRootMetadata, error) {
	labels, err := m.rootLabels(ctx, topic, generation)
	if err != nil {
		return nil, err
	}
	return parseManagedLabels(labels)
}

// rootLabels is every label the topic's boot left on the runtime — the running
// sandbox's when there is one, otherwise the snapshot artifact's. Nil when the
// topic has neither.
func (m *Manager) rootLabels(ctx context.Context, topic string, generation uint64) (map[string]string, error) {
	name, err := SandboxName(topic, generation)
	if err != nil {
		return nil, err
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if err == nil {
		var config struct {
			Labels map[string]string `json:"labels"`
		}
		if err := json.Unmarshal([]byte(handle.ConfigJSON()), &config); err != nil {
			return nil, fmt.Errorf("read runtime labels: %w", err)
		}
		return config.Labels, nil
	}
	if !microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return nil, fmt.Errorf("read root runtime metadata: %w", err)
	}
	snapshot, err := SandboxName(topic, generation)
	if err != nil {
		return nil, fmt.Errorf("resolve root snapshot metadata: %w", err)
	}
	artifact, err := m.runtime.SnapshotOpen(ctx, snapshot)
	if microsandbox.IsKind(err, microsandbox.ErrSnapshotNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read root snapshot metadata: %w", err)
	}
	return artifact.Labels(), nil
}

// RegisteredMintedSecrets is the names the topic's running VM registered as
// minted at boot, and whether that boot recorded them at all. An unrecorded
// boot is not an empty set: it is a sandbox prepared before the node wrote the
// label, and its caller must not stand in a guess for it.
func (m *Manager) RegisteredMintedSecrets(ctx context.Context, topic string, generation uint64) ([]string, bool, error) {
	labels, err := m.rootLabels(ctx, topic, generation)
	if err != nil {
		return nil, false, err
	}
	return parseMintedSecretsLabel(labels)
}
