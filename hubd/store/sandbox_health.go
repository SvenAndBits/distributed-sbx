package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/sandboxhealth"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// SandboxHealthFacts reads the fleet's observations in one query, including
// topics not selected in a browser. A failed read cannot erase issue badges.
func (s *Store) SandboxHealthFacts(ctx context.Context, records map[string]lifecycle.Record) (map[string]sandboxhealth.Facts, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT t.id,COALESCE(l.generation,0),COALESCE(l.relay_proxy_json,'null'),COALESCE(l.relay_armed_json,'{}'),COALESCE(o.warnings,'[]'),COALESCE(l.base_version,''),t.image_tag,
	 COALESCE(s.enabled,0),COALESCE(s.root_bytes,0),COALESCE(s.working_bytes,0),COALESCE(s.volume_bytes,0),COALESCE(s.volume_incarnation,0),COALESCE(s.applied_json,''),COALESCE(s.observation_json,''),COALESCE(s.observation_generation,0),
	 EXISTS(SELECT 1 FROM topic_vault_grants g LEFT JOIN topic_vault v ON v.topic_id=g.topic_id WHERE g.topic_id=t.id AND g.retired=0 AND (g.kind='build' OR v.enabled=1)),
	 (EXISTS(SELECT 1 FROM project_configs c WHERE c.project_id=t.project_id AND c.runtime_changed_at>COALESCE((SELECT n.generation FROM topic_network_applied n WHERE n.topic_id=t.id),0))
	 OR (t.project_id IS NULL AND EXISTS(SELECT 1 FROM adhoc_sandbox_config c WHERE c.runtime_changed_at>COALESCE((SELECT n.generation FROM topic_network_applied n WHERE n.topic_id=t.id),0))))
	 FROM topics t LEFT JOIN topic_lifecycles l ON l.topic_id=t.id LEFT JOIN topic_operations o ON o.topic_id=t.id LEFT JOIN topic_sandbox_storage s ON s.topic_id=t.id`)
	if err != nil {
		return nil, fmt.Errorf("read sandbox health facts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	all := map[string]sandboxhealth.Facts{}
	for rows.Next() {
		var id, proxy, armed, warnings, applied, observation string
		var generation, observed uint64
		var f sandboxhealth.Facts
		if err := rows.Scan(&id, &generation, &proxy, &armed, &warnings, &f.BaseVersion, &f.ImageTag, &f.Storage.Desired.Enabled, &f.Storage.Desired.Capacities.RootBytes, &f.Storage.Desired.Capacities.WorkingBytes, &f.Storage.Desired.Capacities.VolumeBytes, &f.Storage.VolumeIncarnation, &applied, &observation, &observed, &f.GoogleRequired, &f.ConfigPending); err != nil {
			return nil, fmt.Errorf("scan sandbox health: %w", err)
		}
		f.Lifecycle = records[id]
		if err := json.Unmarshal([]byte(proxy), &f.Lifecycle.RelayProxy); err != nil {
			return nil, fmt.Errorf("decode health proxy: %w", err)
		}
		// A past successful boot cannot certify an unobserved proxy forever.
		const relayFreshness = 3 * time.Minute
		f.RelayStale = true
		if value := f.Lifecycle.RelayProxy; value != nil {
			at, err := time.Parse(time.RFC3339Nano, value.ObservedAt)
			f.RelayStale = err != nil || s.now().Sub(at) > relayFreshness
		}
		var boot RelayArmed
		if err := json.Unmarshal([]byte(armed), &boot); err != nil {
			return nil, fmt.Errorf("decode health boot: %w", err)
		}
		f.RelayExpected = boot.Generation == generation && boot.Relay != nil && len(boot.Leases) > 0
		if f.Lifecycle.Op != nil {
			op := *f.Lifecycle.Op
			var err error
			op.Warnings, err = unmarshalWarnings(warnings)
			if err != nil {
				return nil, err
			}
			f.Lifecycle.Op = &op
		}
		f.Storage.TopicID = id
		f.Storage.VolumeIdentity = protocol.DockerVolumeResourceIdentity(id, f.Storage.VolumeIncarnation)
		f.Storage.Stale = true
		if applied != "" {
			if err := json.Unmarshal([]byte(applied), &f.Storage.Applied); err != nil {
				return nil, fmt.Errorf("decode health storage settings: %w", err)
			}
		}
		if observation != "" {
			if err := json.Unmarshal([]byte(observation), &f.Storage.Observation); err != nil {
				return nil, fmt.Errorf("decode health storage observation: %w", err)
			}
			if value := f.Storage.Observation; value != nil {
				f.Storage.Stale = generation != f.Lifecycle.Generation || observed != generation || value.Volumes.Identity != f.Storage.VolumeIdentity || s.now().Sub(value.At) > storageFreshness
			}
		}
		f.Storage.RestartRequired = f.Storage.Applied == nil || *f.Storage.Applied != f.Storage.Desired
		all[id] = f
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read sandbox health rows: %w", err)
	}
	return all, nil
}

// ObserveRelayProxy rejects readings overtaken by a lifecycle change, and only
// updates a running environment. The caller fences the node connection too.
func (s *Store) ObserveRelayProxy(ctx context.Context, topicID string, generation, revision uint64, status protocol.RelayProxyStatus) error {
	status.ObservedAt = s.stamp()
	raw, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("encode relay observation: %w", err)
	}
	_, err = s.exec(ctx, "ObserveRelayProxy", `UPDATE topic_lifecycles SET relay_proxy_json=?,revision=revision+1 WHERE topic_id=? AND generation=? AND revision=? AND state='ready'`, string(raw), topicID, generation, revision)
	if err != nil {
		return fmt.Errorf("observe guest relay: %w", err)
	}
	return nil
}
