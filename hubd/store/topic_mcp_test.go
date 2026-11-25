package store

import (
	"errors"
	"reflect"
	"testing"
)

func TestTopicCreationMCPCommitsAndReplaysOriginalSettings(t *testing.T) {
	t.Parallel()
	for _, withLifecycle := range []bool{false, true} {
		t.Run(map[bool]string{false: "topic", true: "prepare"}[withLifecycle], func(t *testing.T) {
			s, _ := open(t)
			topic := Topic{
				ID: "tpc_mcp", NodeID: "nod_1", CreateRequestID: "req_mcp", Name: "work",
				Repo: "acme/api", Dir: "/work/api", NameSource: NameUser,
				MCP: MCPInitialSettings{
					Enabled:     true,
					Overrides:   map[string]string{"list_topics": "allow", "delete_topic": "blocked"},
					Differences: map[string]string{"delete_topic": "blocked"},
				},
			}
			create := func(input Topic) error {
				if withLifecycle {
					_, err := s.CreateTopicLifecycle(t.Context(), input, "op_mcp", ExecutionProfile{})
					return err
				}
				_, err := createTestTopic(t.Context(), s, input)
				return err
			}
			if err := create(topic); err != nil {
				t.Fatal(err)
			}
			settings, err := s.MCPSettings(t.Context(), topic.ID)
			if err != nil || !settings.Enabled {
				t.Fatalf("initial settings = %+v, %v", settings, err)
			}
			overrides, err := s.MCPTopicOverrides(t.Context(), topic.ID)
			if err != nil || !reflect.DeepEqual(overrides, topic.MCP.Differences) {
				t.Fatalf("initial overrides = %v, %v", overrides, err)
			}
			if err := s.SetTopicMCPEnabled(t.Context(), topic.ID, false); err != nil {
				t.Fatal(err)
			}
			if err := s.SetMCPTopicOverride(t.Context(), topic.ID, "delete_topic", "allow"); err != nil {
				t.Fatal(err)
			}
			// Changed inherited defaults can change normalization, not the request.
			topic.ID = "tpc_retry"
			topic.MCP.Differences = map[string]string{"list_topics": "allow"}
			if err := create(topic); err != nil {
				t.Fatalf("exact retry after settings changed: %v", err)
			}
			settings, err = s.MCPSettings(t.Context(), "tpc_mcp")
			if err != nil || settings.Enabled {
				t.Fatalf("retry replaced current enablement: %+v, %v", settings, err)
			}
			overrides, err = s.MCPTopicOverrides(t.Context(), "tpc_mcp")
			if err != nil || !reflect.DeepEqual(overrides, map[string]string{"delete_topic": "allow"}) {
				t.Fatalf("retry replaced current overrides: %v, %v", overrides, err)
			}
			topic.MCP.Enabled = false
			if err := create(topic); !errors.Is(err, ErrCreateRequestConflict) {
				t.Fatalf("changed enablement = %v", err)
			}
			topic.MCP.Enabled = true
			topic.MCP.Overrides = map[string]string{"delete_topic": "blocked"}
			if err := create(topic); !errors.Is(err, ErrCreateRequestConflict) {
				t.Fatalf("changed explicit defaults = %v", err)
			}
		})
	}
}

func TestTopicCreationMCPRollsBackWithPreparation(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	if _, err := s.writer.ExecContext(t.Context(), `CREATE TRIGGER refuse_mcp_override BEFORE INSERT ON mcp_topic_overrides
 BEGIN SELECT RAISE(ABORT, 'override write failed'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateTopicLifecycle(t.Context(), Topic{
		ID: "tpc_failed", NodeID: "nod_1", CreateRequestID: "req_failed", Repo: "acme/api",
		MCP: MCPInitialSettings{
			Enabled: true, Overrides: map[string]string{"delete_topic": "blocked"},
			Differences: map[string]string{"delete_topic": "blocked"},
		},
	}, "op_failed", ExecutionProfile{})
	if err == nil {
		t.Fatal("creation accepted a failed override insert")
	}
	if _, found, err := s.FindTopic(t.Context(), "tpc_failed"); err != nil || found {
		t.Fatalf("rolled back topic: found %v, %v", found, err)
	}
	if _, found, err := s.Lifecycle(t.Context(), "tpc_failed"); err != nil || found {
		t.Fatalf("rolled back preparation: found %v, %v", found, err)
	}
}
