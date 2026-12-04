package testdb_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	// The driver store.Open uses, registered under "sqlite".
	_ "modernc.org/sqlite"

	_ "github.com/SvenAndBits/distributed-sbx/v2/hubd/internal/testdb"
)

func TestConnectionsCommitWithoutWaitingForTheDisk(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "hub.sqlite")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var journal string
	if err := db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if journal != "wal" {
		t.Fatalf("journal_mode = %q, want wal: the hook must hold for store.Open's connections", journal)
	}
	var synchronous int
	if err := db.QueryRowContext(t.Context(), "PRAGMA synchronous").Scan(&synchronous); err != nil {
		t.Fatal(err)
	}
	if synchronous != 0 {
		t.Fatalf("synchronous = %d, want 0 (OFF)", synchronous)
	}
}
