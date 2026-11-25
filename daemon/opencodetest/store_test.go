package opencodetest

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestStoreUsesOpenCode225Schema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	Store(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, table := range []string{"blob", "blob_ref", "session_part", "schedule", "job", "credential", "session_v2"} {
		var count int
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("missing OpenCode 2.2.6 table %s", table)
		}
	}
	var count int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_schema WHERE name = 'session_pending'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("OpenCode 2.2.6 fixture retains session_pending")
	}
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM pragma_table_info('session_v2') WHERE name = 'time_busy'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("OpenCode 2.2.6 fixture omits session_v2.time_busy")
	}
}
