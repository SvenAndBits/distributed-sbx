package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// baselineTables is every table the baseline creates. A table added to the
// schema is added here with the code that reads and writes it.
var baselineTables = []string{
	"adhoc_sandbox_config", "browser_requests", "checkout_reads", "enrollment_tokens",
	"fleet_credentials", "fleet_machine_nodes", "fleet_machines", "fleet_pending_requests",
	"fleet_permits", "fleet_settings", "forgotten_topics", "github", "gitlab",
	"google_connection", "hub_configuration", "launch_shells", "mcp_hub_overrides",
	"mcp_topic_overrides", "network_silence", "node_alerts", "node_icons", "nodes", "notices",
	"operator", "operator_sessions", "preview_settings", "project_configs",
	"project_credentials", "project_docker_cache", "project_favorites", "project_icons",
	"project_move_nodes", "project_moves", "project_nodes", "projects", "registry_credentials",
	"relay_authorities", "relay_settings", "sandbox_instrumentation", "sandbox_logging",
	"sandbox_storage_defaults", "ssh_keys", "ssh_settings", "topic_denial_saturation",
	"topic_denials", "topic_fleet_shares", "topic_lifecycles", "topic_network_applied",
	"topic_operations", "topic_sandbox_storage", "topic_ssh",
	"topic_vault", "topic_vault_grants", "topic_vault_network_applied", "topic_views", "topics",
}

// removedTables are tables the schema must not contain.
var removedTables = []string{
	"go_connections", "meta_connections", "topic_pulls", "review_evidence", "ideas",
	"idea_assets", "idea_cameras", "idea_categories", "idea_category_assignments", "idea_links",
	"idea_work_cards", "topic_groups", "topic_placements", "topic_initial_project_snapshots",
	"artifacts", "artifact_data", "artifact_files", "artifact_scenarios",
	"artifact_scenario_builds", "artifact_scenario_manifests", "topic_links", "archives",
	"archive_captures", "archive_continuations", "archive_heads", "archive_records",
	"archive_restores", "archive_search", "archive_settings", "archive_shutdown", "mounts",
	"mount_blobs", "mount_file_details", "mount_items", "mount_manifest_entries",
	"mount_manifests", "mount_secret_key", "mount_versions", "harness_setup",
	"harness_setup_hosts", "harness_setup_npm_scopes", "harness_setup_npm_tokens",
	"launch_harness_env", "launch_harness_settings", "sessions", "deleted_sessions",
	"session_archive_sources", "session_env", "session_facts", "session_phases",
	"session_tag_templates", "session_tags", "session_temp_counter", "native_deletion_barriers",
	"topic_network_silence",
}

func TestAFreshDatabaseHoldsTheBaselineSchema(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := openAt(t, filepath.Join(t.TempDir(), "hub.sqlite"))

	version, err := userVersion(ctx, store.writer)
	if err != nil || version != SchemaVersion() {
		t.Fatalf("user_version = %d, %v; want %d", version, err, SchemaVersion())
	}
	var id int64
	if err := store.writer.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id); err != nil || id != ApplicationID {
		t.Fatalf("application_id = %d, %v; want %d", id, err, ApplicationID)
	}

	tables := schemaNames(t, store.writer, "table")
	for _, removed := range removedTables {
		if slices.Contains(tables, removed) {
			t.Errorf("the baseline creates %s, a table of a removed feature", removed)
		}
	}
	want := slices.Sorted(slices.Values(baselineTables))
	if !slices.Equal(tables, want) {
		t.Fatalf("tables = %q\nwant %q", tables, want)
	}
	triggers := schemaNames(t, store.writer, "trigger")
	wantTriggers := []string{"archive_browser_requests_insert", "archive_browser_requests_update", "initialize_sandbox_storage"}
	if !slices.Equal(triggers, wantTriggers) {
		t.Fatalf("triggers = %q, want %q", triggers, wantTriggers)
	}
}

// Every table and column of the baseline is named by the package's non-test
// code, so the schema carries nothing the hub no longer reads or writes.
func TestEveryBaselineTableAndColumnIsNamedByTheCode(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := openAt(t, freshDatabase(t))

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var code strings.Builder
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "migrations.go" {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		code.Write(source)
	}
	named := func(name string) bool {
		return regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(code.String())
	}

	for _, table := range schemaNames(t, store.writer, "table") {
		if !named(table) {
			t.Errorf("table %s is not named outside migrations.go", table)
		}
		rows, err := store.writer.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
		if err != nil {
			t.Fatal(err)
		}
		var columns []string
		for rows.Next() {
			var column string
			if err := rows.Scan(&column); err != nil {
				t.Fatal(err)
			}
			columns = append(columns, column)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			if !named(column) {
				t.Errorf("column %s.%s is not named outside migrations.go", table, column)
			}
		}
	}
}

// Every topic runs in a sandbox, so every new topic gets the default storage.
func TestEveryTopicStartsWithTheDefaultSandboxStorage(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	store := openAt(t, freshDatabase(t))
	if _, err := store.writer.ExecContext(ctx, "INSERT INTO topics (id, node_id, name, created_at) VALUES ('tpc_1', 'nod_1', 'one', '')"); err != nil {
		t.Fatal(err)
	}
	var enabled, root, working, volume int64
	if err := store.writer.QueryRowContext(ctx,
		"SELECT enabled, root_bytes, working_bytes, volume_bytes FROM topic_sandbox_storage WHERE topic_id = 'tpc_1'",
	).Scan(&enabled, &root, &working, &volume); err != nil {
		t.Fatalf("read the topic's sandbox storage: %v", err)
	}
	if enabled != 1 || root != 8<<30 || working != 32<<30 || volume != 8<<30 {
		t.Fatalf("storage = %d %d %d %d, want the defaults", enabled, root, working, volume)
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	path := freshDatabase(t)

	first := openAt(t, path)
	if _, err := first.CreateEnrollmentToken(ctx, TokenGrant{}); err != nil {
		t.Fatalf("issue token: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second := openAt(t, path)
	tokens, err := second.ListEnrollmentTokens(ctx)
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	if len(tokens) != 1 {
		t.Fatalf("reopened database has %d tokens, want the 1 it was left with", len(tokens))
	}
}

// The loud failure: a file written by a hub that knew more than this one.
func TestOpenRefusesADatabaseFromANewerHub(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	path := freshDatabase(t)
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := raw.ExecContext(ctx, "PRAGMA user_version = 9999"); err != nil {
		t.Fatalf("set version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	store, err := openTest(ctx, path, testCipher(t), DefaultFleetApprovalLifetime)
	if err == nil {
		_ = store.Close()
		t.Fatal("opened a database from a newer hub, which would quietly lose what it holds")
	}
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "newer hub") {
		t.Fatalf("error = %v, want one wrapping ErrSchema that names a newer hub", err)
	}
}

// A database these migrations did not create has no upgrade path: the hub
// refuses it at startup, names the file, and leaves it as it was.
func TestOpenRefusesADatabaseItDidNotCreate(t *testing.T) {
	t.Parallel()

	for name, version := range map[string]int{
		"a released schema":            32,
		"a schema at the same version": 1,
		"tables without a version":     0,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "hub.sqlite")
			raw, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatalf("open raw: %v", err)
			}
			if _, err := raw.ExecContext(ctx, `CREATE TABLE sessions (id TEXT PRIMARY KEY);
INSERT INTO sessions VALUES ('ses_1');
PRAGMA user_version = `+strconv.Itoa(version)); err != nil {
				t.Fatalf("write the foreign schema: %v", err)
			}
			if err := raw.Close(); err != nil {
				t.Fatalf("close raw: %v", err)
			}

			store, err := openTest(ctx, path, testCipher(t), DefaultFleetApprovalLifetime)
			if err == nil {
				_ = store.Close()
				t.Fatal("opened a database these migrations did not create")
			}
			if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), path) ||
				!strings.Contains(err.Error(), "needs a fresh database") {
				t.Fatalf("error = %v, want ErrSchema naming %s and asking for a fresh database", err, path)
			}

			raw, err = sql.Open("sqlite", "file:"+path+"?mode=ro")
			if err != nil {
				t.Fatalf("reopen raw: %v", err)
			}
			defer func() { _ = raw.Close() }()
			if after, err := userVersion(ctx, raw); err != nil || after != version {
				t.Fatalf("user_version after the refusal = %d, %v; want %d", after, err, version)
			}
			var id string
			if err := raw.QueryRowContext(ctx, "SELECT id FROM sessions").Scan(&id); err != nil || id != "ses_1" {
				t.Fatalf("the foreign rows after the refusal = %q, %v", id, err)
			}
			if tables := schemaNames(t, raw, "table"); !slices.Equal(tables, []string{"sessions"}) {
				t.Fatalf("tables after the refusal = %q, want only the foreign one", tables)
			}
		})
	}
}

func TestForeignSchema(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name          string
		applied       int
		applicationID int64
		objects       int
		foreign       bool
	}{
		{"a new empty file", 0, 0, 0, false},
		{"a migrated database", 1, ApplicationID, 40, false},
		{"a database from a newer hub", 2, ApplicationID, 40, false},
		{"tables without a version", 0, 0, 1, true},
		{"the application id without a version", 0, ApplicationID, 0, true},
		{"a version without the application id", 1, 0, 40, true},
		{"another application id", 1, 7, 40, true},
	} {
		if got := ForeignSchema(c.applied, c.applicationID, c.objects); got != c.foreign {
			t.Errorf("%s: ForeignSchema = %v, want %v", c.name, got, c.foreign)
		}
	}
}

// schemaNames is every schema object of a type, SQLite's own excluded, sorted.
func schemaNames(t *testing.T, db *sql.DB, kind string) []string {
	t.Helper()

	rows, err := db.QueryContext(t.Context(),
		"SELECT name FROM sqlite_schema WHERE type = ? AND name NOT LIKE 'sqlite_%' ORDER BY name", kind)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return names
}
