// Package durability tests production SQLite settings without the testdb hook.
package durability_test

import (
	"context"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"modernc.org/sqlite"
)

func TestOpenUsesNormalWriterSynchronous(t *testing.T) {
	// Register before Open creates any connections. The store's test binary
	// imports testdb, which overrides DSN pragmas with OFF; this binary must not.
	var observed atomic.Int64
	observed.Store(-1)
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		if !strings.Contains(dsn, "journal_mode(WAL)") {
			return nil
		}
		rows, err := conn.QueryContext(context.Background(), "PRAGMA synchronous", nil)
		if err != nil {
			return err
		}
		defer rows.Close() //nolint:errcheck // read-only pragma
		values := make([]driver.Value, 1)
		if err := rows.Next(values); err != nil {
			return err
		}
		mode, ok := values[0].(int64)
		if !ok {
			return fmt.Errorf("synchronous has type %T", values[0])
		}
		observed.Store(mode)
		return nil
	})
	path := filepath.Join(t.TempDir(), "hub.sqlite")
	s, err := store.Open(t.Context(), path, nil, store.DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if mode := observed.Load(); mode != 1 {
		t.Fatalf("writer synchronous = %d, want 1 (NORMAL); -1 means no writer opened", mode)
	}
}
