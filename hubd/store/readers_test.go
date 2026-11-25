package store

import (
	"database/sql"
	"strings"
	"testing"
)

func TestReadPoolIsBoundedAndReadOnly(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	for _, pool := range []struct {
		name     string
		database *sql.DB
		size     int
	}{{"operational", s.readers, operationalReadConnections}} {
		t.Run(pool.name, func(t *testing.T) {
			if got := pool.database.Stats().MaxOpenConnections; got != pool.size {
				t.Fatalf("connection limit = %d, want %d", got, pool.size)
			}
			var queryOnly int
			if err := pool.database.QueryRowContext(t.Context(), "PRAGMA query_only").Scan(&queryOnly); err != nil || queryOnly != 1 {
				t.Fatalf("query_only = %d, %v", queryOnly, err)
			}
			if _, err := pool.database.ExecContext(t.Context(), "CREATE TABLE forbidden_read_pool_write (id INTEGER)"); err == nil || !strings.Contains(err.Error(), "readonly") {
				t.Fatalf("read pool write = %v, want readonly error", err)
			}
		})
	}
}
