package doctor_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
)

func TestUpdateBackupKeepsLiveWALRowsAndTheFirstSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub's database.db")
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)"}
	live, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Close() })
	for _, statement := range []string{
		"PRAGMA user_version = 42",
		"CREATE TABLE nodes (id TEXT PRIMARY KEY)",
		"INSERT INTO nodes VALUES ('before')",
	} {
		if _, err := live.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if wal, err := os.Stat(path + "-wal"); err != nil || wal.Size() == 0 {
		t.Fatalf("a live, nonempty WAL is required: %v", err)
	}
	// immutable deliberately ignores WAL: the marker must not be in the main
	// file, or a plain file copy could pass this test.
	mainDSN := url.URL{Scheme: "file", Path: path, RawQuery: "immutable=1"}
	main, err := sql.Open("sqlite", mainDSN.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = main.Close() })
	var id string
	if err := main.QueryRowContext(t.Context(), "SELECT id FROM nodes").Scan(&id); err == nil {
		t.Fatal("the row is already in the main database; this cannot catch a file copy")
	}

	note, err := doctor.BackupHubDatabase(t.Context(), path, "v7.7.0")
	if err != nil || !strings.Contains(note, "backed up to") {
		t.Fatalf("backup: %q, %v", note, err)
	}
	backup := path + ".before-7.7.0"
	if schemaOf(t, backup) != 42 {
		t.Fatal("backup did not preserve the schema version")
	}
	backupDSN := url.URL{Scheme: "file", Path: backup, RawQuery: "mode=ro"}
	snapshot, err := sql.Open("sqlite", backupDSN.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Close() })
	if err := snapshot.QueryRowContext(t.Context(), "SELECT id FROM nodes").Scan(&id); err != nil || id != "before" {
		t.Fatalf("snapshot missed the WAL row: %q, %v", id, err)
	}
	var integrity string
	if err := snapshot.QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("snapshot integrity: %q, %v", integrity, err)
	}
	info, err := os.Stat(backup)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup must be private: %v, %v", info, err)
	}
	first, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.ExecContext(t.Context(), "INSERT INTO nodes VALUES ('after')"); err != nil {
		t.Fatal(err)
	}
	note, err = doctor.BackupHubDatabase(t.Context(), path, "v7.7.0")
	if err != nil || !strings.Contains(note, "earlier attempt is kept") {
		t.Fatalf("retry: %q, %v", note, err)
	}
	again, err := os.ReadFile(backup)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("retry changed the first snapshot: %v", err)
	}
}

func TestFailedUpdateBackupCanBeRetried(t *testing.T) {
	for _, failure := range []string{"invalid database", "cancelled"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "hub.db")
			ctx := t.Context()
			if failure == "invalid database" {
				if err := os.WriteFile(path, []byte("not SQLite"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				database(t, path, 42)
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if _, err := doctor.BackupHubDatabase(ctx, path, "v7.7.0"); err == nil {
				t.Fatal("backup succeeded despite its failed precondition")
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 || entries[0].Name() != "hub.db" {
				t.Fatalf("failed backup left a destination or staging files: %v, %v", entries, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			database(t, path, 42)
			if _, err := doctor.BackupHubDatabase(t.Context(), path, "v7.7.0"); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if schemaOf(t, path+".before-7.7.0") != 42 {
				t.Fatal("retry did not write a complete backup")
			}
		})
	}
}

func TestUpdateBackupRejectsUnsafeNamesAndDestinations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	database(t, path, 42)
	for _, args := range [][2]string{{"relative.db", "v7.7.0"}, {path, "v"}, {path, "v7/../elsewhere"}} {
		if _, err := doctor.BackupHubDatabase(t.Context(), args[0], args[1]); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	target := filepath.Join(t.TempDir(), "absent")
	backup := path + ".before-7.7.0"
	if err := os.Symlink(target, backup); err != nil {
		t.Fatal(err)
	}
	if _, err := doctor.BackupHubDatabase(t.Context(), path, "v7.7.0"); err == nil {
		t.Fatal("accepted a dangling symlink as a previous backup")
	}
	if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("wrote through a dangling destination symlink: %v", err)
	}
}
