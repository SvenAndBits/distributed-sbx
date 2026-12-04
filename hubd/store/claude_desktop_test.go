package store

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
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

// TestTheClaudeDesktopMigrationKeepsWhatEachTopicHadOpen: a booted topic gets
// the switch on, and its last boot counted as on, only when that boot composed
// the anthropic login; every other booted topic gets it off with its last boot
// off. A topic that never booted keeps its creation answer, on.
func TestTheClaudeDesktopMigrationKeepsWhatEachTopicHadOpen(t *testing.T) {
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
	// Stamps as 1.1.0 composed them: the brokered logins go in front of the
	// project's own services.
	stamps := map[string]string{
		"tpc_default":       "secrets:\n  services: [anthropic, opencode-anthropic, openai, xai]\n",
		"tpc_opencode":      "harnesses: [opencode]\nsecrets:\n  services: [opencode-anthropic, openai, xai]\n",
		"tpc_custom_claude": "image: {ref: example.com/claude:1}\nharnesses: [claude-code]\nsecrets:\n  services: [anthropic, github]\n",
		"tpc_custom_other":  "image: {ref: example.com/other:1}\nharnesses: [opencode]\nsecrets:\n  services: [opencode-anthropic, github]\n",
	}
	want := map[string]bool{"tpc_default": true, "tpc_opencode": false, "tpc_custom_claude": true, "tpc_custom_other": false}
	for id, yamlText := range stamps {
		applied, err := json.Marshal(AppliedSandboxConfig{
			Stamp:       &protocol.EffectiveSandboxConfig{YAML: []byte(yamlText)},
			OperationID: "opn_" + id, ResourceGeneration: 1, BuildKnown: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		// The 1.1.0 stamp had no claudeDesktop key.
		var fields map[string]any
		if err := json.Unmarshal(applied, &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "claudeDesktop")
		if applied, err = json.Marshal(fields); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.ExecContext(ctx, `INSERT INTO topics (id, node_id, name, created_at, create_request_id) VALUES (?, 'nod_1', ?, '2026-11-01T00:00:00Z', ?)`, id, id, "req_"+id); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.ExecContext(ctx, `INSERT INTO topic_lifecycles (topic_id, state, generation, revision, applied_sandbox_config) VALUES (?, 'ready', 1, 1, ?)`, id, string(applied)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.ExecContext(ctx, `
INSERT INTO topics (id, node_id, name, created_at, create_request_id) VALUES ('tpc_new', 'nod_1', 'new', '2026-11-01T00:00:00Z', '');
INSERT INTO topic_lifecycles (topic_id, state, generation, revision, applied_sandbox_config) VALUES ('tpc_new', 'preparing', 1, 1, NULL);`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s := openAt(t, path)
	for id, on := range want {
		if got, err := s.TopicClaudeDesktop(ctx, id); err != nil || got != on {
			t.Fatalf("%s switch after the migration = %t, %v; want %t", id, got, err, on)
		}
		if pending, err := s.ClaudeDesktopRestartPending(ctx, id); err != nil || pending {
			t.Fatalf("%s restart pending after the migration = %t, %v; want none", id, pending, err)
		}
		applied, err := s.AppliedSandboxConfig(ctx, id)
		if err != nil || applied == nil || applied.ClaudeDesktop != on || applied.OperationID != "opn_"+id || !applied.BuildKnown ||
			string(applied.Stamp.YAML) != stamps[id] {
			t.Fatalf("%s applied configuration after the migration = %+v, %v", id, applied, err)
		}
	}
	if on, err := s.TopicClaudeDesktop(ctx, "tpc_new"); err != nil || !on {
		t.Fatalf("never-booted switch after the migration = %t, %v; want on", on, err)
	}
	if pending, err := s.ClaudeDesktopRestartPending(ctx, "tpc_new"); err != nil || pending {
		t.Fatalf("never-booted restart pending = %t, %v; want none", pending, err)
	}
	if applied, err := s.AppliedSandboxConfig(ctx, "tpc_new"); err != nil || applied != nil {
		t.Fatalf("a topic that never booted gained an applied configuration: %+v, %v", applied, err)
	}
	// A creation request from before the switch omitted it, which reads as on.
	var created bool
	if err := s.readers.QueryRowContext(ctx, "SELECT create_claude_desktop FROM topics WHERE id='tpc_opencode'").Scan(&created); err != nil || !created {
		t.Fatalf("recorded creation answer = %t, %v; want on", created, err)
	}
}

// TestTheClaudeDesktopMigrationRefusesAnUnreadableStamp: a stored applied
// configuration the migration cannot read fails the migration, naming the
// topic and what the operator can do, instead of guessing a switch.
func TestTheClaudeDesktopMigrationRefusesAnUnreadableStamp(t *testing.T) {
	t.Parallel()
	for name, applied := range map[string]string{
		"bad JSON": `{"stamp":`,
		"no stamp": `{"operationId":"opn_1"}`,
		"bad YAML": `{"stamp":{"yaml":"` + base64.StdEncoding.EncodeToString([]byte("secrets: [unclosed")) + `"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			raw, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "hub.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			if err := apply(ctx, raw, 0, migrations[0]); err != nil {
				t.Fatal(err)
			}
			if _, err := raw.ExecContext(ctx, `
INSERT INTO topics (id, node_id, name, created_at, create_request_id) VALUES ('tpc_broken', 'nod_1', 'broken', '2026-11-01T00:00:00Z', '');
INSERT INTO topic_lifecycles (topic_id, state, generation, revision, applied_sandbox_config) VALUES ('tpc_broken', 'ready', 1, 1, ?);`, applied); err != nil {
				t.Fatal(err)
			}
			err = migrate(ctx, raw)
			if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "topic tpc_broken") ||
				!strings.Contains(err.Error(), "restore the database backup distributed-doctor took") {
				t.Fatalf("migration of an unreadable stamp = %v, want a schema error naming the topic and the backup", err)
			}
			var version int
			if err := raw.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != len(migrations)-1 {
				t.Fatalf("user_version after the failed step = %d, %v; want %d", version, err, len(migrations)-1)
			}
		})
	}
}
