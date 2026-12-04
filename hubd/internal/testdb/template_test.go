package testdb_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/internal/testdb"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestTemplateCopiesCommittedWALAndIsolatesStores(t *testing.T) {
	t.Parallel()
	var initialized atomic.Int32
	const original = "template operator"
	copyDatabase := testdb.Template(func(ctx context.Context, path string) error {
		initialized.Add(1)
		db, err := store.Open(ctx, path, nil, store.DefaultFleetApprovalLifetime)
		if err != nil {
			return err
		}
		if err := db.SetOperatorPassword(ctx, original); err != nil {
			return errors.Join(err, db.Close())
		}
		return db.Close()
	})

	// Every caller starts from the committed template, including callers after
	// the first one's temporary directory has been removed by testing cleanup.
	for _, phase := range []string{"parallel copies", "after cleanup"} {
		t.Run(phase, func(t *testing.T) {
			for _, name := range []string{"first", "second", "third"} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					path := copyDatabase(t)
					// Read the version before Store.Open can migrate anything.
					raw, err := sql.Open("sqlite", path)
					if err != nil {
						t.Fatal(err)
					}
					var version int
					readErr := raw.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version)
					if err := errors.Join(readErr, raw.Close()); err != nil {
						t.Fatal(err)
					}
					if version != store.SchemaVersion() {
						t.Fatalf("copied schema = %d, want %d", version, store.SchemaVersion())
					}
					db, err := store.Open(t.Context(), path, nil, store.DefaultFleetApprovalLifetime)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := db.Close(); err != nil {
							t.Error(err)
						}
					})
					if got, err := db.OperatorPasswordHash(t.Context()); err != nil || got != original {
						t.Fatalf("copied operator = %q, err %v; want %q", got, err, original)
					}
					if err := db.SetOperatorPassword(t.Context(), t.Name()); err != nil {
						t.Fatal(err)
					}
					if got, err := db.OperatorPasswordHash(t.Context()); err != nil || got != t.Name() {
						t.Fatalf("private operator = %q, err %v; want %q", got, err, t.Name())
					}
				})
			}
		})
	}
	if got := initialized.Load(); got != 1 {
		t.Fatalf("template initialized %d times, want once", got)
	}
}

func TestCopierRefusesToReplaceADatabase(t *testing.T) {
	t.Parallel()
	copyInto := testdb.Copier(func(ctx context.Context, path string) error {
		db, err := store.Open(ctx, path, nil, store.DefaultFleetApprovalLifetime)
		if err != nil {
			return err
		}
		return db.Close()
	})
	dir := t.TempDir()
	path, err := copyInto(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("an existing hub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := copyInto(dir); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second copy into %s: %v, want %v", dir, err, fs.ErrExist)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "an existing hub" {
		t.Fatalf("existing database = %q, err %v; want it unchanged", data, err)
	}
}
