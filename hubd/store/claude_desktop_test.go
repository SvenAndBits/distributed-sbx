package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/protocol"
)

func TestTopicClaudeDesktopIsCreatedAndChanged(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	for _, on := range []bool{true, false} {
		topic := Topic{
			ID: map[bool]string{true: "tpc_on", false: "tpc_off"}[on], NodeID: "nod_1",
			Name: "work", NameSource: NameUser, ClaudeDesktop: on,
		}
		if _, err := createTestTopic(ctx, s, topic); err != nil {
			t.Fatal(err)
		}
		got, err := s.TopicClaudeDesktop(ctx, topic.ID)
		if err != nil || got != on {
			t.Fatalf("%s switch = %t, %v; want %t", topic.ID, got, err, on)
		}
	}
	if err := s.SetTopicClaudeDesktop(ctx, "tpc_on", false); err != nil {
		t.Fatal(err)
	}
	if got, err := s.TopicClaudeDesktop(ctx, "tpc_on"); err != nil || got {
		t.Fatalf("switch after turning it off = %t, %v", got, err)
	}
	if err := s.SetTopicClaudeDesktop(ctx, "tpc_missing", true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("set on an unknown topic = %v, want sql.ErrNoRows", err)
	}
	if _, err := s.TopicClaudeDesktop(ctx, "tpc_missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read of an unknown topic = %v, want sql.ErrNoRows", err)
	}
}

func TestTopicCreationRetryWithAnotherClaudeDesktopAnswerConflicts(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	topic := Topic{ID: "tpc_retry", NodeID: "nod_1", CreateRequestID: "req_retry", Name: "work", NameSource: NameUser, ClaudeDesktop: true}
	if _, err := createTestTopic(ctx, s, topic); err != nil {
		t.Fatal(err)
	}
	same := topic
	same.ID = "tpc_retry_again"
	if found, err := createTestTopic(ctx, s, same); err != nil || found.ID != topic.ID {
		t.Fatalf("an exact retry = %+v, %v; want the committed topic", found, err)
	}
	other := same
	other.ClaudeDesktop = false
	if _, err := createTestTopic(ctx, s, other); !errors.Is(err, ErrCreateRequestConflict) {
		t.Fatalf("a retry that turns the switch off = %v, want ErrCreateRequestConflict", err)
	}
}

func TestClaudeDesktopRestartPendingComparesTheLastBoot(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	topic := Topic{ID: "tpc_pending", NodeID: "nod_1", Name: "work", NameSource: NameUser, ClaudeDesktop: true}
	if _, err := createTestTopic(ctx, s, topic); err != nil {
		t.Fatal(err)
	}
	pending := func(want bool) {
		t.Helper()
		if got, err := s.ClaudeDesktopRestartPending(ctx, topic.ID); err != nil || got != want {
			t.Fatalf("restart pending = %t, %v; want %t", got, err, want)
		}
	}
	// A topic that never booted applies the switch at its first boot.
	pending(false)
	if err := s.SetTopicClaudeDesktop(ctx, topic.ID, false); err != nil {
		t.Fatal(err)
	}
	pending(false)
	applied, err := json.Marshal(AppliedSandboxConfig{Stamp: &protocol.EffectiveSandboxConfig{}, ClaudeDesktop: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, "UPDATE topic_lifecycles SET applied_sandbox_config=? WHERE topic_id=?", string(applied), topic.ID); err != nil {
		t.Fatal(err)
	}
	pending(true)
	if err := s.SetTopicClaudeDesktop(ctx, topic.ID, true); err != nil {
		t.Fatal(err)
	}
	pending(false)
}

// TestTheClaudeDesktopMigrationKeepsExistingTopicsOpen: topics from before the
// switch had the destinations open through the default harness pair, so they
// get the switch on and a last boot that counts as one with it on.
func TestTheClaudeDesktopMigrationKeepsExistingTopicsOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "hub.sqlite")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(ctx, raw, 0, migrations[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `
INSERT INTO topics (id, node_id, name, created_at, create_request_id) VALUES
  ('tpc_booted', 'nod_1', 'booted', '2026-11-01T00:00:00Z', 'req_booted'),
  ('tpc_new', 'nod_1', 'new', '2026-11-01T00:00:00Z', '');
INSERT INTO topic_lifecycles (topic_id, state, generation, revision, applied_sandbox_config) VALUES
  ('tpc_booted', 'ready', 1, 1, '{"stamp":{"yaml":""},"operationId":"opn_1","resourceGeneration":1,"buildKnown":true}'),
  ('tpc_new', 'preparing', 1, 1, NULL);`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s := openAt(t, path)
	for _, id := range []string{"tpc_booted", "tpc_new"} {
		if on, err := s.TopicClaudeDesktop(ctx, id); err != nil || !on {
			t.Fatalf("%s switch after the migration = %t, %v; want on", id, on, err)
		}
		if pending, err := s.ClaudeDesktopRestartPending(ctx, id); err != nil || pending {
			t.Fatalf("%s restart pending after the migration = %t, %v; want none", id, pending, err)
		}
	}
	applied, err := s.AppliedSandboxConfig(ctx, "tpc_booted")
	if err != nil || applied == nil || !applied.ClaudeDesktop || applied.OperationID != "opn_1" || !applied.BuildKnown {
		t.Fatalf("applied configuration after the migration = %+v, %v", applied, err)
	}
	if applied, err := s.AppliedSandboxConfig(ctx, "tpc_new"); err != nil || applied != nil {
		t.Fatalf("a topic that never booted gained an applied configuration: %+v, %v", applied, err)
	}
	// A creation request from before the switch omitted it, which reads as on.
	var created bool
	if err := s.readers.QueryRowContext(ctx, "SELECT create_claude_desktop FROM topics WHERE id='tpc_booted'").Scan(&created); err != nil || !created {
		t.Fatalf("recorded creation answer = %t, %v; want on", created, err)
	}
}
