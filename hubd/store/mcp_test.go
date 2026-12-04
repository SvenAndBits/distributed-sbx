package store

import (
	"database/sql"
	"errors"
	"maps"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
)

func TestMCPPersistsSparseOverridesAndEnabledFlag(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	topic := createSandboxTopic(t, s, "tpc_mcp").TopicID
	settings, err := s.MCPSettings(ctx, topic)
	if err != nil || settings.Enabled {
		t.Fatalf("initial settings = %+v, %v", settings, err)
	}
	for _, level := range []string{"allow", "approval", "blocked"} {
		if err := s.SetMCPHubOverride(ctx, "hub_"+level, level); err != nil {
			t.Fatal(err)
		}
		if err := s.SetMCPTopicOverride(ctx, topic, "topic_"+level, level); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetMCPHubOverride(ctx, "hub_allow", "approval"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMCPTopicOverride(ctx, topic, "topic_allow", "approval"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMCPHubOverride(ctx, "hub_blocked", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMCPTopicOverride(ctx, topic, "topic_blocked", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTopicMCPEnabled(ctx, topic, true); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := s.writer.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, path)
	settings, err = s.MCPSettings(ctx, topic)
	if err != nil || !settings.Enabled {
		t.Fatalf("reopened settings = %+v, %v", settings, err)
	}
	hub, err := s.MCPHubOverrides(ctx)
	if err != nil || !maps.Equal(hub, map[string]string{"hub_allow": "approval", "hub_approval": "approval"}) {
		t.Fatalf("hub overrides = %v, %v", hub, err)
	}
	if err := s.SetTopicMCPEnabled(ctx, topic, false); err != nil {
		t.Fatal(err)
	}
	overrides, err := s.MCPTopicOverrides(ctx, topic)
	if err != nil || !maps.Equal(overrides, map[string]string{"topic_allow": "approval", "topic_approval": "approval"}) {
		t.Fatalf("disabled topic overrides = %v, %v", overrides, err)
	}
	settings, err = s.MCPSettings(ctx, topic)
	if err != nil || settings.Enabled {
		t.Fatalf("disabled settings = %+v, %v", settings, err)
	}
}

func TestMCPRejectsUnknownTopicAndInvalidOverrides(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	if _, err := createTestTopic(ctx, s, Topic{ID: "tpc_mcp", NodeID: "nod_1", Name: "mcp"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTopicMCPEnabled(ctx, "missing", true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown topic enable: %v", err)
	}
	if err := s.SetMCPTopicOverride(ctx, "missing", "tool", "allow"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown topic override: %v", err)
	}
	if _, err := s.MCPSettings(ctx, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown settings: %v", err)
	}
	for _, pair := range [][2]string{{"", "allow"}, {" ", "allow"}, {"tool", "ALLOW"}, {"tool", "invalid"}} {
		if err := s.SetMCPHubOverride(ctx, pair[0], pair[1]); !errors.Is(err, ErrInvalidMCPOverride) {
			t.Fatalf("invalid hub override %v: %v", pair, err)
		}
		if err := s.SetMCPTopicOverride(ctx, "tpc_mcp", pair[0], pair[1]); !errors.Is(err, ErrInvalidMCPOverride) {
			t.Fatalf("invalid topic override %v: %v", pair, err)
		}
	}
}

func TestMCPRetainsSettingsThroughLifecycleAndCascadesOnDelete(t *testing.T) {
	t.Parallel()
	for _, kind := range []lifecycle.Kind{lifecycle.KindSuspend, lifecycle.KindRestart, lifecycle.KindRecreate} {
		t.Run(string(kind), func(t *testing.T) {
			s, _ := open(t)
			enrolFixtureNode(t, s, "nod_1")
			ctx := t.Context()
			topic := createSandboxTopic(t, s, "tpc_mcp").TopicID
			ready := makeReady(t, s, topic, "op_1")
			if err := s.SetTopicMCPEnabled(ctx, topic, true); err != nil {
				t.Fatal(err)
			}
			if err := s.SetMCPTopicOverride(ctx, topic, "tool", "approval"); err != nil {
				t.Fatal(err)
			}
			if err := s.SetMCPHubOverride(ctx, "tool", "blocked"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.IntendLifecycle(ctx, topic, kind, "op_2", ready.Revision); err != nil {
				t.Fatal(err)
			}
			marked := true
			for _, patch := range []TopicViewPatch{{Stopped: &marked}, {Archived: &marked}} {
				if _, err := s.SetTopicView(ctx, "nod_1", topic, patch); err != nil {
					t.Fatal(err)
				}
				settings, err := s.MCPSettings(ctx, topic)
				if err != nil || !settings.Enabled {
					t.Fatalf("filed topic settings = %+v, %v", settings, err)
				}
				overrides, err := s.MCPTopicOverrides(ctx, topic)
				if err != nil || overrides["tool"] != "approval" {
					t.Fatalf("filed topic overrides = %v, %v", overrides, err)
				}
			}
			settings, err := s.MCPSettings(ctx, topic)
			if err != nil || !settings.Enabled {
				t.Fatalf("retained settings = %+v, %v", settings, err)
			}
			overrides, err := s.MCPTopicOverrides(ctx, topic)
			if err != nil || overrides["tool"] != "approval" {
				t.Fatalf("retained overrides = %v, %v", overrides, err)
			}
			if removed, err := s.ForgetTopic(ctx, topic, "nod_1"); err != nil || !removed {
				t.Fatalf("delete topic = %v, %v", removed, err)
			}
			overrides, err = s.MCPTopicOverrides(ctx, topic)
			if err != nil || len(overrides) != 0 {
				t.Fatalf("deleted topic overrides = %v, %v", overrides, err)
			}
			hub, err := s.MCPHubOverrides(ctx)
			if err != nil || hub["tool"] != "blocked" {
				t.Fatalf("retained hub overrides = %v, %v", hub, err)
			}
		})
	}
}
