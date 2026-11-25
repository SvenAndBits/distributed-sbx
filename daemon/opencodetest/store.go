// Package opencodetest creates OpenCode stores for tests that cannot run the
// pinned OpenCode binary. Production code never creates OpenCode's store.
package opencodetest

import (
	"database/sql"
	_ "embed"
	"os"
	"testing"

	_ "modernc.org/sqlite"
)

// The full DDL and schema migration journal of a store a fresh, isolated
// OpenCode 2.2.6 created; testdata/generate regenerates it.
//
//go:embed opencode-2.2.6-schema.sql
var schema string

// Store creates an empty OpenCode 2.2.6 store at path, which must not exist.
func Store(t testing.TB, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := db.ExecContext(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
}
