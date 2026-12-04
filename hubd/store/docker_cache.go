package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// HasDockerCacheDeclaration gates optional lifecycle hooks using hub-held facts
// only. A surviving cache report also permits checks which remove old disks
// after the declaration disappears. Completed empty-cache reports do not.
func (s *Store) HasDockerCacheDeclaration(ctx context.Context, project int64, node string) (bool, error) {
	// Caller identity: ad-hoc topics have no project cache to check.
	if project == 0 {
		return false, nil
	}
	rows, err := s.readers.QueryContext(ctx, `
	 SELECT 'hub',yaml FROM project_configs WHERE project_id=?
	 UNION ALL
	 SELECT 'applied',l.applied_sandbox_config FROM topic_lifecycles l JOIN topics t ON t.id=l.topic_id
	 WHERE t.project_id=? AND t.node_id=? AND l.applied_sandbox_config IS NOT NULL
	 UNION ALL
	 SELECT 'report',report FROM project_docker_cache WHERE project_id=? AND node_id=?
	 UNION ALL
	 SELECT 'cleanup',golden_context FROM forgotten_topics WHERE node_id=? AND golden_context<>'' AND json_extract(golden_context,'$.projectId')=?`, project, project, node, project, node, node, project)
	if err != nil {
		return false, fmt.Errorf("read Docker cache hook evidence: %w", err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err is checked below
	var hub []byte
	var appliedConfigs []string
	retained := false
	reportSeen := false
	for rows.Next() {
		var kind, raw string
		if err := rows.Scan(&kind, &raw); err != nil {
			return false, fmt.Errorf("read Docker cache hook evidence row: %w", err)
		}
		switch kind {
		case "hub":
			hub = []byte(raw)
		case "applied":
			appliedConfigs = append(appliedConfigs, raw)
		case "cleanup":
			var cleanup GoldenCleanupContext
			if err := json.Unmarshal([]byte(raw), &cleanup); err != nil {
				return false, fmt.Errorf("decode deleted topic cache evidence: %w", err)
			}
			if cleanup.AppliedConfig != "" {
				appliedConfigs = append(appliedConfigs, cleanup.AppliedConfig)
			}
		case "report":
			reportSeen = true
			var report protocol.DockerCacheReport
			if err := json.Unmarshal([]byte(raw), &report); err != nil {
				return false, fmt.Errorf("decode retained cache evidence: %w", err)
			}
			retained = report.GoldenID != "" || len(report.Refs) > 0 || report.State != "current"
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read remaining Docker cache hook evidence: %w", err)
	}
	if retained {
		return true, nil
	} // An old or pending disk still needs lifecycle checks, including removal.
	declared, err := declaresDockerCache(nil, hub)
	if err != nil || declared {
		return declared, err
	}
	for _, raw := range appliedConfigs {
		var applied AppliedSandboxConfig
		if err := json.Unmarshal([]byte(raw), &applied); err != nil {
			return false, fmt.Errorf("decode cache hook applied configuration: %w", err)
		}
		// Disk evidence must be a stamped configuration, not an invented empty baseline.
		if applied.Stamp == nil {
			return false, errors.New("cache hook applied configuration has no stamp")
		}
		declared, err := declaresDockerCache(applied.Stamp.YAML, hub)
		if err != nil || declared {
			return declared, err
		}
		// Without a report, a previously applied declaration may still own a
		// disk. Permit one removal check; a completed empty report clears it.
		if !reportSeen {
			declared, err := declaresDockerCache(applied.Stamp.YAML, nil)
			if err != nil || declared {
				return declared, err
			}
		}
	}
	return false, nil
}

func declaresDockerCache(file, hub []byte) (bool, error) {
	cfg, err := sandbox.Merge(file, hub)
	if err != nil {
		return false, fmt.Errorf("read cache hook declaration: %w", err)
	}
	return len(cfg.Docker.Cache.Images) > 0 || len(cfg.Docker.Cache.Compose) > 0, nil
}

// ClaimGoldenCheck makes terminal-report redelivery idempotent for lifecycle
// hooks. Cache checks are optional work, not part of durable topic success.
func (s *Store) ClaimGoldenCheck(ctx context.Context, topic, operation string) (bool, error) {
	result, err := s.exec(ctx, "ClaimGoldenCheck", `UPDATE topic_operations SET golden_check_sent=1 WHERE topic_id=? AND id=? AND status='succeeded' AND golden_check_sent=0`, topic, operation)
	if err != nil {
		return false, fmt.Errorf("claim lifecycle cache check: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read lifecycle cache claim result: %w", err)
	}
	return count == 1, nil
}

func (s *Store) ClaimForgottenGoldenCheck(ctx context.Context, topic, operation string) (bool, error) {
	result, err := s.exec(ctx, "ClaimForgottenGoldenCheck", `UPDATE forgotten_topics SET golden_check_sent=1 WHERE topic_id=? AND operation_id=? AND golden_check_sent=0`, topic, operation)
	if err != nil {
		return false, fmt.Errorf("claim deleted topic cache check: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read deleted topic cache claim result: %w", err)
	}
	return count == 1, nil
}

func (s *Store) PutDockerCacheReport(ctx context.Context, report protocol.DockerCacheReport) error {
	data, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode Docker cache report: %w", err)
	}
	_, err = s.exec(ctx, "PutDockerCacheReport", `INSERT INTO project_docker_cache(node_id,project_id,report,updated_at) VALUES(?,?,?,?)
	 ON CONFLICT(node_id,project_id) DO UPDATE SET report=excluded.report,updated_at=excluded.updated_at`, report.Node, report.Project, string(data), s.stamp())
	if err != nil {
		return fmt.Errorf("store project Docker cache report: %w", err)
	}
	return nil
}

func (s *Store) DockerCacheReports(ctx context.Context, project int64) ([]protocol.DockerCacheReport, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT report FROM project_docker_cache WHERE project_id=? ORDER BY node_id`, project)
	if err != nil {
		return nil, fmt.Errorf("read Docker cache reports: %w", err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err is checked below
	reports := []protocol.DockerCacheReport{}
	for rows.Next() {
		var raw string
		var report protocol.DockerCacheReport
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("read Docker cache report row: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &report); err != nil {
			return nil, fmt.Errorf("decode Docker cache report: %w", err)
		}
		reports = append(reports, report)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read remaining Docker cache reports: %w", err)
	}
	return reports, nil
}

// DockerCacheDir retains the latest topic's checkout location when a project
// still has topics on this node. No topics means the canonical node path applies.
func (s *Store) DockerCacheDir(ctx context.Context, project int64, node string) (string, error) {
	var dir string
	err := s.readers.QueryRowContext(ctx, `SELECT dir FROM topics WHERE project_id=? AND node_id=? ORDER BY created_at DESC,id DESC LIMIT 1`, project, node).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read Docker cache checkout directory: %w", err)
	}
	return dir, nil
}

// GoldenImage reads cached provenance, not mutable desired configuration. The
// most recently ready topic supplies an image even if a newer prepare failed.
func (s *Store) GoldenImage(ctx context.Context, project int64, node string) (protocol.GoldenImage, error) {
	return goldenImage(ctx, s.readers, project, node)
}

func goldenImage(ctx context.Context, q querier, project int64, node string) (protocol.GoldenImage, error) {
	var image protocol.GoldenImage
	err := q.QueryRowContext(ctx, `SELECT l.digest,l.image,t.image_tag FROM topic_lifecycles l JOIN topics t ON t.id=l.topic_id
	 WHERE t.project_id=? AND t.node_id=? AND l.digest<>'' ORDER BY t.created_at DESC,t.id DESC LIMIT 1`, project, node).Scan(&image.Digest, &image.DeclaredImage, &image.ImageTag)
	if errors.Is(err, sql.ErrNoRows) {
		return image, nil
	} // A first preparation has not published an image yet.
	if err != nil {
		return image, fmt.Errorf("read cached golden VM image: %w", err)
	}
	return image, nil
}

func (s *Store) GoldenGuestRegistries(ctx context.Context, project int64, node string) ([]string, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT DISTINCT g.host FROM topic_vault_grants g JOIN topics t ON t.id=g.topic_id JOIN topic_vault v ON v.topic_id=t.id
	 LEFT JOIN topic_views tv ON tv.topic_id=t.id AND tv.node_id=t.node_id
	 WHERE t.project_id=? AND t.node_id=? AND COALESCE(tv.archived,0)=0 AND v.enabled=1
	 AND g.kind='build' AND g.retired=0 AND g.guest=1 ORDER BY g.host`, project, node)
	if err != nil {
		return nil, fmt.Errorf("read golden guest registries: %w", err)
	}
	defer rows.Close() //nolint:errcheck // rows.Err is checked below
	hosts := []string{}
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, fmt.Errorf("read golden guest registry row: %w", err)
		}
		hosts = append(hosts, host)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read remaining golden guest registries: %w", err)
	}
	return hosts, nil
}
