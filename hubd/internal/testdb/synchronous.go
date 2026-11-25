package testdb

import (
	"context"
	"fmt"

	"modernc.org/sqlite"
)

// Every SQLite connection in a test binary that links this package commits
// without waiting for the disk.
//
// A test's database is scratch: nothing a test asserts has to survive the
// machine losing power, which is all synchronous=FULL adds over OFF — a
// process that dies still loses nothing, because the pages are in the page
// cache. What FULL costs is an fsync per commit, and on the CI runners a flush
// goes to a disk the host shares with every other guest, so a test that waits
// out a neighbour's teardown times out on a disk it never meant to measure.
// TestSSHControlSignsOverRealTunnelWithoutDeliveringPrivateKeys did: its
// ten-second clock covers eleven commits.
//
// At init, because the driver's hook list is not safe to append to while any
// connection is opening, and every test in the binary may open one.
func init() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		if _, err := conn.ExecContext(context.Background(), "PRAGMA synchronous = OFF", nil); err != nil {
			return fmt.Errorf("stop test commits waiting for the disk: %w", err)
		}
		return nil
	})
}
