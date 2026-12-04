package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"go.yaml.in/yaml/v4"
)

var (
	ErrAdhocSandboxConfigConflict = errors.New("ad-hoc sandbox configuration changed")
	ErrInvalidAdhocSandboxConfig  = errors.New("invalid ad-hoc sandbox configuration")
)

type AdhocSandboxConfig struct {
	YAML       string `json:"yaml"`
	Generation int64  `json:"generation"`
	Present    bool   `json:"present"`
}

// AdhocSandboxConfig reads the hub-wide layer. An absent layer uses sandbox
// defaults; a deleted layer retains its generation to fence stale editors.
func (s *Store) AdhocSandboxConfig(ctx context.Context) (AdhocSandboxConfig, error) {
	var cfg AdhocSandboxConfig
	err := s.readers.QueryRowContext(ctx, "SELECT yaml, updated_at FROM adhoc_sandbox_config WHERE id = 1").Scan(&cfg.YAML, &cfg.Generation)
	// An unsaved layer intentionally has no row and uses the sandbox defaults.
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("read ad-hoc sandbox config: %w", err)
	}
	cfg.Present = cfg.YAML != ""
	return cfg, nil
}

func (s *Store) PutAdhocSandboxConfig(ctx context.Context, cfg AdhocSandboxConfig) (AdhocSandboxConfig, error) {
	if err := ValidateAdhocSandboxConfig(cfg); err != nil {
		return AdhocSandboxConfig{}, err
	}
	return s.changeAdhocSandboxConfig(ctx, "PutAdhocSandboxConfig", &cfg.Generation, func(AdhocSandboxConfig) (AdhocSandboxConfig, error) { return cfg, nil })
}

func (s *Store) DeleteAdhocSandboxConfig(ctx context.Context, expected int64) (AdhocSandboxConfig, error) {
	return s.changeAdhocSandboxConfig(ctx, "DeleteAdhocSandboxConfig", &expected, func(AdhocSandboxConfig) (AdhocSandboxConfig, error) { return AdhocSandboxConfig{}, nil })
}

// AppendAdhocSandboxAllow serializes with all config writes on SQLite's single
// writer and preserves comments and unrelated YAML keys.
func (s *Store) AppendAdhocSandboxAllow(ctx context.Context, hosts []string) (AdhocSandboxConfig, error) {
	return s.changeAdhocSandboxConfig(ctx, "AppendAdhocSandboxAllow", nil, func(cfg AdhocSandboxConfig) (AdhocSandboxConfig, error) {
		data, err := appendAllowYAML(cfg.YAML, hosts)
		if err != nil {
			return cfg, fmt.Errorf("%w: %w", ErrInvalidAdhocSandboxConfig, err)
		}
		cfg.YAML = string(data)
		return cfg, ValidateAdhocSandboxConfig(cfg)
	})
}

func (s *Store) changeAdhocSandboxConfig(ctx context.Context, operation string, expected *int64, change func(AdhocSandboxConfig) (AdhocSandboxConfig, error)) (AdhocSandboxConfig, error) {
	return writeValue(ctx, s, operation, func(tx *sql.Tx) (AdhocSandboxConfig, error) {
		var current AdhocSandboxConfig
		err := tx.QueryRowContext(ctx, "SELECT yaml, updated_at FROM adhoc_sandbox_config WHERE id = 1").Scan(&current.YAML, &current.Generation)
		// An unsaved layer has no row; its first write starts at generation zero.
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return current, fmt.Errorf("read ad-hoc sandbox config: %w", err)
		}
		// Caller validation: stale editors cannot overwrite or recreate a newer layer.
		if expected != nil && *expected != current.Generation {
			return current, ErrAdhocSandboxConfigConflict
		}
		next, err := change(current)
		if err != nil {
			return current, err
		}
		// Identical writes leave the runtime revision and editor generation unchanged.
		if next.YAML == current.YAML {
			current.Present = current.YAML != ""
			return current, nil
		}
		updated := s.now().UnixMilli()
		// Generation ordering must survive multiple writes in one clock tick or rollback.
		if updated <= current.Generation {
			updated = current.Generation + 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO adhoc_sandbox_config(id, yaml, updated_at, runtime_changed_at) VALUES(1, ?, ?, ?)
 ON CONFLICT(id) DO UPDATE SET yaml=excluded.yaml, updated_at=excluded.updated_at, runtime_changed_at=excluded.runtime_changed_at`, next.YAML, updated, updated); err != nil {
			return current, fmt.Errorf("write ad-hoc sandbox config: %w", err)
		}
		next.Generation, next.Present = updated, next.YAML != ""
		return next, nil
	})
}

// ValidateAdhocSandboxConfig refuses checkout-dependent keys even when empty.
func ValidateAdhocSandboxConfig(cfg AdhocSandboxConfig) error {
	if err := validateAdhocSandboxConfig(cfg); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidAdhocSandboxConfig, err)
	}
	return nil
}

func validateAdhocSandboxConfig(cfg AdhocSandboxConfig) error {
	if err := validateProjectConfigText(ProjectConfig{YAML: cfg.YAML}); err != nil {
		return err
	}
	// Caller validation: deleting a layer requires the generation-checked delete API.
	if cfg.YAML == "" {
		return errors.New("ad-hoc sandbox configuration is empty")
	}
	var root map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(cfg.YAML), &root); err != nil {
		return fmt.Errorf("decode ad-hoc sandbox YAML: %w", err)
	}
	for _, key := range []struct{ section, child string }{{"build", ""}, {"host", "expose"}, {"env", "files"}, {"secrets", "sources"}} {
		node, present := root[key.section]
		if key.child != "" && present {
			var children map[string]yaml.Node
			if err := node.Decode(&children); err != nil {
				return fmt.Errorf("decode %s: %w", key.section, err)
			}
			_, present = children[key.child]
		}
		// Caller validation: these keys require a host checkout that does not exist.
		if present {
			name := key.section
			if key.child != "" {
				name += "." + key.child
			}
			return fmt.Errorf("%s is not supported for ad-hoc sandboxes", name)
		}
	}
	if err := sandbox.Check([]byte(cfg.YAML)); err != nil {
		return fmt.Errorf("validate ad-hoc sandbox YAML: %w", err)
	}
	decoded, err := sandbox.Decode([]byte(cfg.YAML))
	if err != nil {
		return fmt.Errorf("decode ad-hoc sandbox YAML: %w", err)
	}
	// Caller validation: ad-hoc preparation does not evaluate checkout expressions.
	if !decoded.Image.IsZero() && decoded.Image.Const() == "" {
		return errors.New("image must be a constant for ad-hoc sandboxes")
	}
	return nil
}
