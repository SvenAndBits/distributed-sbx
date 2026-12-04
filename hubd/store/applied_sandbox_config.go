package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// AppliedSandboxConfig is the last successful boot, independent of the retained
// operation and of mutable checkout provenance observations.
type AppliedSandboxConfig struct {
	Stamp              *protocol.EffectiveSandboxConfig `json:"stamp"`
	OperationID        string                           `json:"operationId"`
	ResourceGeneration uint64                           `json:"resourceGeneration"`
	BuildKnown         bool                             `json:"buildKnown"`
	// ClaudeDesktop is the Claude Desktop switch that boot's command carried.
	ClaudeDesktop bool `json:"claudeDesktop"`
}

func (s *Store) AppliedSandboxConfig(ctx context.Context, topicID string) (*AppliedSandboxConfig, error) {
	return readAppliedSandboxConfig(ctx, s.readers, topicID)
}

func readAppliedSandboxConfig(ctx context.Context, q querier, topicID string) (*AppliedSandboxConfig, error) {
	var raw sql.NullString
	if err := q.QueryRowContext(ctx, "SELECT applied_sandbox_config FROM topic_lifecycles WHERE topic_id=?", topicID).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("read applied sandbox configuration: %w", err)
	}
	// NULL until a prepare, restart or recreate of the topic succeeds with a
	// pinned configuration: the topic has never booted, so there is no
	// applied configuration to report.
	if !raw.Valid {
		return nil, nil
	}
	var applied AppliedSandboxConfig
	if err := json.Unmarshal([]byte(raw.String), &applied); err != nil {
		return nil, fmt.Errorf("decode applied sandbox configuration: %w", err)
	}
	if applied.Stamp == nil {
		return nil, fmt.Errorf("applied sandbox configuration has no stamp")
	}
	return &applied, nil
}

// promoteAppliedSandboxConfig runs only after the caller's success and custody
// fences, in the transaction that records that successful boot.
func promoteAppliedSandboxConfig(ctx context.Context, tx *sql.Tx, topicID string, op *lifecycle.Operation, snapshot *LifecycleSnapshot, recoverProfile bool) error {
	if op == nil || op.Status != lifecycle.StatusSucceeded || (op.Kind != lifecycle.KindPrepare && op.Kind != lifecycle.KindRestart && op.Kind != lifecycle.KindRecreate) {
		return nil
	}
	resourceGeneration := snapshot.ResourceGeneration
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT relay_command_json FROM topic_operations WHERE topic_id=? AND id=?", topicID, op.ID).Scan(&raw); err != nil {
		return fmt.Errorf("read successful boot command: %w", err)
	}
	// Caller validation: an operation whose command was never pinned has no
	// configuration to promote. hubd's dispatch pins every command before
	// sending it, so only store callers that record success without
	// dispatching (the store and API test fixtures) reach this; it is removed
	// once those fixtures pin their commands.
	if raw == "" {
		return nil
	}
	var command protocol.LifecycleCommand
	if err := json.Unmarshal([]byte(raw), &command); err != nil {
		return fmt.Errorf("decode successful boot command: %w", err)
	}
	if command.EffectiveSandboxConfig == nil {
		return nil
	} // A command without configuration has no sandbox baseline.
	// Promotion requires the pinned command's exact operation.
	if command.TopicID != topicID || command.OperationID != op.ID || command.Generation != op.Generation || command.Kind != protocol.OperationKind(op.Kind) {
		return fmt.Errorf("%w: successful boot command does not match operation custody", lifecycle.ErrInvalidReport)
	}
	if recoverProfile && op.Kind != lifecycle.KindRestart {
		// Inventory can recover success without the terminal profile report.
		// The pinned stamp proves harnesses and the recipe declaration. An
		// evaluated image expression cannot be recovered from checkout inputs;
		// keep its image reference unknown and retain the observed digest.
		cfg, err := sandbox.Decode(command.EffectiveSandboxConfig.YAML)
		if err != nil {
			return fmt.Errorf("decode recovered execution profile: %w", err)
		}
		harnesses, err := marshalHarnesses(cfg.Harnesses)
		if err != nil {
			return err
		}
		dockerfile := ""
		if cfg.Build != nil {
			dockerfile = cfg.Build.Dockerfile
		}
		if _, err := tx.ExecContext(ctx, "UPDATE topic_lifecycles SET image=?,dockerfile=?,harnesses=? WHERE topic_id=?", cfg.Image.Const(), dockerfile, harnesses, topicID); err != nil {
			return fmt.Errorf("recover execution profile: %w", err)
		}
		snapshot.Profile = ExecutionProfile{Image: cfg.Image.Const(), Dockerfile: dockerfile, Harnesses: cfg.Harnesses}
	}
	known := op.Kind != lifecycle.KindRestart
	if !known {
		previous, err := readAppliedSandboxConfig(ctx, tx, topicID)
		if err != nil {
			return err
		}
		known = previous != nil && previous.BuildKnown && previous.ResourceGeneration == resourceGeneration
	}
	applied := AppliedSandboxConfig{Stamp: command.EffectiveSandboxConfig, OperationID: op.ID, ResourceGeneration: resourceGeneration, BuildKnown: known, ClaudeDesktop: command.ClaudeDesktop}
	encoded, err := json.Marshal(applied)
	if err != nil {
		return fmt.Errorf("encode applied sandbox configuration: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE topic_lifecycles SET applied_sandbox_config=? WHERE topic_id=?", string(encoded), topicID); err != nil {
		return fmt.Errorf("promote applied sandbox configuration: %w", err)
	}
	return nil
}
