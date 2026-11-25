package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"go.yaml.in/yaml/v4"
)

var (
	ErrProjectNotFound       = errors.New("project not found")
	ErrProjectConfigConflict = errors.New("project configuration changed")
	ErrInvalidProjectConfig  = errors.New("invalid project configuration")
)

type ProjectConfig struct {
	Dockerfile        string `json:"dockerfile"`
	DockerfileEnabled bool   `json:"dockerfileEnabled"`
	YAML              string `json:"yaml"`
	Generation        int64  `json:"generation"`
	Present           bool   `json:"present"`
}

// ProjectConfig reads the hub layer. A deleted layer retains its generation,
// so a stale editor cannot recreate it after another tab deleted it.
func (s *Store) ProjectConfig(ctx context.Context, repo int64) (ProjectConfig, error) {
	var cfg ProjectConfig
	var name string
	err := s.readers.QueryRowContext(ctx, `SELECT p.namespace, COALESCE(c.yaml, ''), COALESCE(c.updated_at, 0), COALESCE(c.dockerfile,''), COALESCE(c.dockerfile_enabled,0)
	 FROM projects p LEFT JOIN project_configs c ON c.project_id = p.id WHERE p.id = ?`, repo).
		Scan(&name, &cfg.YAML, &cfg.Generation, &cfg.Dockerfile, &cfg.DockerfileEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, ErrProjectNotFound
	}
	if err != nil {
		return cfg, fmt.Errorf("read project config %d: %w", repo, err)
	}
	cfg.Present = cfg.YAML != ""
	return cfg, nil
}

// PutProjectConfig applies an optimistic write; generation zero creates a
// layer. A deletion leaves an empty tombstone rather than rewinding the clock.
func (s *Store) PutProjectConfig(ctx context.Context, repo int64, bundle ProjectConfig) (ProjectConfig, error) {
	if err := validateProjectConfigText(bundle); err != nil {
		return ProjectConfig{}, fmt.Errorf("%w: %w", ErrInvalidProjectConfig, err)
	}
	if bundle.YAML == "" {
		return ProjectConfig{}, fmt.Errorf("%w: project configuration is empty", ErrInvalidProjectConfig)
	}
	if bundle.DockerfileEnabled {
		if err := ValidateProjectConfig(bundle); err != nil {
			return ProjectConfig{}, err
		}
	}
	return s.changeProjectConfig(ctx, "PutProjectConfig", repo, &bundle.Generation, func(_ ProjectConfig) (ProjectConfig, error) { return bundle, nil })
}

func (s *Store) DeleteProjectConfig(ctx context.Context, repo int64, expected int64) (ProjectConfig, error) {
	return s.changeProjectConfig(ctx, "DeleteProjectConfig", repo, &expected, func(_ ProjectConfig) (ProjectConfig, error) { return ProjectConfig{}, nil })
}

// AppendProjectAllow adds exact host rules to the hub document without
// rewriting comments or any other YAML keys. Concurrent Allows serialize on
// the store's single SQLite writer and each sees the previous write.
func (s *Store) AppendProjectAllow(ctx context.Context, repo int64, hosts []string) (ProjectConfig, error) {
	return s.changeProjectConfig(ctx, "AppendProjectAllow", repo, nil, func(bundle ProjectConfig) (ProjectConfig, error) {
		data, err := appendAllowYAML(bundle.YAML, hosts)
		if err != nil {
			return bundle, err
		}
		bundle.YAML = string(data)
		return bundle, ValidateProjectConfig(bundle)
	})
}

// appendAllowYAML preserves comments and unrelated keys for both hub config layers.
func appendAllowYAML(current string, hosts []string) ([]byte, error) {
	var doc yaml.Node
	if current == "" {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	} else if err := yaml.Unmarshal([]byte(current), &doc); err != nil {
		return nil, fmt.Errorf("decode sandbox config: %w", err)
	}
	// Valid empty or null YAML documents represent defaults, not a mapping yet.
	if len(doc.Content) == 0 || doc.Content[0].Tag == "!!null" {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	root := doc.Content[0]
	network := mappingValue(root, "network")
	if network == nil {
		network = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "network"}, network)
	}
	// Null sections are valid default settings until the first rule is appended.
	if network.Tag == "!!null" {
		*network = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: network.HeadComment, LineComment: network.LineComment}
	}
	allow := mappingValue(network, "allow")
	if allow == nil {
		allow = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		network.Content = append(network.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "allow"}, allow)
	}
	// An explicit null allowlist has the same semantics as an absent one.
	if allow.Tag == "!!null" {
		*allow = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", HeadComment: allow.HeadComment, LineComment: allow.LineComment}
	}
	for _, host := range hosts {
		canonical := sandbox.CanonicalHost(host)
		if slices.ContainsFunc(allow.Content, func(entry *yaml.Node) bool { return sandbox.CanonicalHost(entry.Value) == canonical }) {
			continue
		}
		allow.Content = append(allow.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: host})
	}
	data, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, fmt.Errorf("encode sandbox config: %w", err)
	}
	if err := sandbox.Check(data); err != nil {
		return nil, fmt.Errorf("validate sandbox config: %w", err)
	}
	return data, nil
}

func mappingValue(parent *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			return parent.Content[i+1]
		}
	}
	return nil
}

func (s *Store) changeProjectConfig(ctx context.Context, operation string, repo int64, expected *int64, change func(ProjectConfig) (ProjectConfig, error)) (ProjectConfig, error) {
	return writeValue(ctx, s, operation, func(tx *sql.Tx) (ProjectConfig, error) {
		var project int64
		if err := tx.QueryRowContext(ctx, "SELECT id FROM projects WHERE id = ?", repo).Scan(&project); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ProjectConfig{}, ErrProjectNotFound
			}
			return ProjectConfig{}, fmt.Errorf("find project %d: %w", repo, err)
		}
		var current ProjectConfig
		var runtimeChanged int64
		err := tx.QueryRowContext(ctx, "SELECT yaml, updated_at, dockerfile, dockerfile_enabled, runtime_changed_at FROM project_configs WHERE project_id = ?", project).Scan(&current.YAML, &current.Generation, &current.Dockerfile, &current.DockerfileEnabled, &runtimeChanged)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ProjectConfig{}, fmt.Errorf("read project config %d: %w", repo, err)
		}
		if expected != nil && *expected != current.Generation {
			return ProjectConfig{}, ErrProjectConfigConflict
		}
		next, err := change(current)
		if err != nil {
			return ProjectConfig{}, err
		}
		if next.YAML == current.YAML && next.Dockerfile == current.Dockerfile && next.DockerfileEnabled == current.DockerfileEnabled {
			current.Present = current.YAML != ""
			return current, nil
		}
		updated := s.now().UnixMilli()
		if updated <= current.Generation {
			updated = current.Generation + 1
		}
		if next.YAML != current.YAML || next.DockerfileEnabled != current.DockerfileEnabled || next.DockerfileEnabled && next.Dockerfile != current.Dockerfile {
			runtimeChanged = updated
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_configs(project_id, yaml, updated_at, dockerfile, dockerfile_enabled, runtime_changed_at) VALUES(?, ?, ?, ?, ?, ?)
	 ON CONFLICT(project_id) DO UPDATE SET yaml=excluded.yaml, updated_at=excluded.updated_at, dockerfile=excluded.dockerfile, dockerfile_enabled=excluded.dockerfile_enabled, runtime_changed_at=excluded.runtime_changed_at`, project, next.YAML, updated, next.Dockerfile, next.DockerfileEnabled, runtimeChanged); err != nil {
			return ProjectConfig{}, fmt.Errorf("write project config %d: %w", repo, err)
		}
		next.Generation, next.Present = updated, next.YAML != ""
		return next, nil
	})
}

const (
	MaxProjectConfigDocumentBytes = 64 << 10
	MaxProjectConfigBundleBytes   = 1 << 20
)

// ValidateProjectConfig validates caller-supplied documents before persistence.
func ValidateProjectConfig(bundle ProjectConfig) error {
	if err := validateProjectConfig(bundle); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidProjectConfig, err)
	}
	return nil
}

func validateProjectConfig(bundle ProjectConfig) error {
	if err := validateProjectConfigText(bundle); err != nil {
		return err
	}
	if bundle.YAML == "" {
		return errors.New("project configuration is empty")
	}
	if err := sandbox.Check([]byte(bundle.YAML)); err != nil {
		return fmt.Errorf("validate project YAML: %w", err)
	}
	if bundle.DockerfileEnabled {
		if strings.TrimSpace(bundle.Dockerfile) == "" {
			return errors.New("enabled Dockerfile must not be empty")
		}
		cfg, err := sandbox.Merge(nil, []byte(bundle.YAML))
		if err != nil {
			return fmt.Errorf("read companion declaration: %w", err)
		}
		if cfg.Build == nil || strings.TrimSpace(cfg.Build.Dockerfile) == "" {
			return errors.New("enabled Dockerfile requires explicit build.dockerfile")
		}
		if len(cfg.Harnesses) == 0 {
			return errors.New("enabled Dockerfile requires explicit harnesses")
		}
	}
	return nil
}

func validateProjectConfigText(bundle ProjectConfig) error {
	for _, document := range []struct{ name, text string }{{"YAML", bundle.YAML}, {"Dockerfile", bundle.Dockerfile}} {
		if !utf8.ValidString(document.text) {
			return fmt.Errorf("%s must be UTF-8", document.name)
		}
		if len(document.text) > MaxProjectConfigDocumentBytes {
			return fmt.Errorf("%s exceeds %d bytes", document.name, MaxProjectConfigDocumentBytes)
		}
	}
	return nil
}
