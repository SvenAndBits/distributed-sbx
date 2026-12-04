// Package storetest gives tests outside hubd/store a hub database at the
// current schema, migrated once per test binary rather than once per test.
// Opening it finds no migration to run. Tests about migrating open a fresh
// file instead.
//
// Tests name a database only through Database: Open (or OpenContext in a
// program) for a store, Raw (or RawReadOnly) for SQL assertions on the same
// database, and Hubd for a hubd process on it.
package storetest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/internal/testdb"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
)

var template = testdb.Copier(func(ctx context.Context, path string) error {
	db, err := store.Open(ctx, path, nil, store.DefaultFleetApprovalLifetime)
	if err != nil {
		return fmt.Errorf("migrate the template: %w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close the template: %w", err)
	}
	return nil
})

// Database names an owned hub database for a test. Every Open, Raw and Hubd of
// one Database reaches the same rows and the same file storage root.
type Database struct {
	path string
}

// New is a database of t's own, removed when t ends.
func New(t *testing.T) Database {
	t.Helper()
	d, err := Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Copy creates a private copy of a historical database before any migrations
// run. Use Raw to seed old rows and Open to exercise the real upgrade.
func Copy(t *testing.T, source string) Database {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "hub.db")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return Database{path: path}
}

// Create is a database in dir, for programs without a *testing.T. The caller
// owns dir and removes it.
func Create(dir string) (Database, error) {
	path, err := template(dir)
	if err != nil {
		return Database{}, fmt.Errorf("create a hub test database: %w", err)
	}
	return Database{path: path}, nil
}

// Open is a store on a new database of t's own. Use New and Database.Open
// when the test opens the database a second time.
func Open(t *testing.T, options ...Option) *store.Store {
	t.Helper()
	return New(t).Open(t, options...)
}

// Option changes how Database.Open opens the store.
type Option func(*openOptions)

type openOptions struct {
	cipher *crypt.Cipher
	now    func() time.Time
}

// WithCipher opens the store with a data encryption key. Without it every
// secret operation returns store.ErrSecretsUnavailable.
func WithCipher(cipher *crypt.Cipher) Option {
	return func(o *openOptions) { o.cipher = cipher }
}

// WithClock opens the store with a clock for timestamps and expiry decisions.
func WithClock(now func() time.Time) Option {
	return func(o *openOptions) { o.now = now }
}

// Open is a store on d, closed when t ends. A test may close it earlier to
// open d again.
func (d Database) Open(t *testing.T, options ...Option) *store.Store {
	t.Helper()
	s, err := d.OpenContext(t.Context(), options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close the hub test database: %v", err)
		}
	})
	return s
}

// OpenContext is a store on d for programs without a *testing.T. The caller
// closes it.
func (d Database) OpenContext(ctx context.Context, options ...Option) (*store.Store, error) {
	o := openOptions{now: time.Now}
	for _, option := range options {
		option(&o)
	}
	s, err := store.OpenWithClock(ctx, d.path, o.cipher, o.now, store.DefaultFleetApprovalLifetime)
	if err != nil {
		return nil, fmt.Errorf("open the hub test database: %w", err)
	}
	return s, nil
}

// rawBusyTimeout is how long a Raw statement waits for a lock a running store
// holds before it fails, the store's own busy timeout.
const rawBusyTimeout = 5 * time.Second

// Raw is a plain SQL connection pool on d for seeding and asserting on rows,
// closed when t ends. Foreign keys are enforced, as in the store, and a
// statement waits up to rawBusyTimeout for a lock the store holds.
func (d Database) Raw(t *testing.T) *sql.DB {
	t.Helper()
	return d.raw(t, "_pragma=foreign_keys(1)")
}

// RawReadOnly is Raw for assertions that must not write: every write fails.
func (d Database) RawReadOnly(t *testing.T) *sql.DB {
	t.Helper()
	return d.raw(t, "mode=ro&_pragma=query_only(1)")
}

func (d Database) raw(t *testing.T, query string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?%s&_pragma=busy_timeout(%d)", url.PathEscape(d.path), query, rawBusyTimeout.Milliseconds()))
	if err != nil {
		t.Fatalf("open the hub test database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the hub test database: %v", err)
		}
	})
	return db
}

// DataDir is the data directory hubd uses when started with the arguments Hubd
// returns: the directory that holds the database.
func (d Database) DataDir() string {
	return filepath.Dir(d.path)
}

// Hubd is what starts a distributed-hubd verb on d: args go after the verb,
// and env entries ("NAME=value") are added to the process environment.
func (d Database) Hubd() (args, env []string) {
	return []string{"--db", d.path, "--data-dir", d.DataDir()}, nil
}
