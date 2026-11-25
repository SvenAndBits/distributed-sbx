package doctor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// BackupHubDatabase takes a live SQLite snapshot before the hub migrates it,
// named for what it comes before: the release an update moves to, or the
// schema fix found the database would be migrated to. The privileged helper
// calls this whole operation: an operator may not even be able to stat the
// system daemon's database directory. A retry keeps an existing backup; a
// database never created needs none.
//
// It copies the database, which holds everything the hub keeps except its
// encryption key files: this snapshot is what a schema migration with no down
// path can be undone from.
func BackupHubDatabase(ctx context.Context, path, label string) (string, error) {
	// The caller must name the daemon's actual database, independent of the
	// working directory sudo or the operator happens to use.
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("database path %q is not absolute", path)
	}
	version := strings.TrimPrefix(label, "v")
	// The caller supplies a label, never a destination path. Keep the backup
	// beside the source even when this internal command is invoked by hand.
	if version == "" || strings.ContainsAny(version, "/\\\x00") {
		return "", fmt.Errorf("invalid backup label %q", label)
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		// A hub that has never started has nothing on disk to migrate.
		return "has no database yet, so nothing to back up", nil
	} else if err != nil {
		return "", fmt.Errorf("look at the hub's database: %w", err)
	}

	backup := filepath.Clean(path) + ".before-" + version
	if info, err := os.Lstat(backup); err == nil {
		// Only a regular backup on disk is an earlier attempt, not a directory
		// or a symlink that might point somewhere unrelated (or nowhere).
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s exists but is not a regular backup file", backup)
		}
		return fmt.Sprintf("database backup at %s from an earlier attempt is kept", backup), nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("look at the backup: %w", err)
	}
	if err := snapshot(ctx, path, backup); err != nil {
		return "", err
	}
	return fmt.Sprintf("database backed up to %s", backup), nil
}

// snapshot copies a database to a path that must not already exist.
//
// Through the driver, with VACUUM INTO, and not with a file copy. hubd runs its
// database in WAL mode, so committed rows sit in the -wal file beside it until a
// checkpoint — and a copy of the main file alone, taken while the hub is up, is
// a 4 KB file with no tables in it. The state this repair answers is precisely
// the one where the old hub is still running. VACUUM INTO writes a consistent
// copy of the whole database through SQLite's own reader, which knows about the
// log.
//
// What this backup is for is a schema migration with no down path, and the
// rows such a migration rewrites are all in this file.
//
// The snapshot is built privately beside its destination and published with
// an exclusive link. A failed VACUUM leaves no apparent backup for a retry to
// keep, and even an empty file or a symlink at the destination is never replaced.
func snapshot(ctx context.Context, from, to string) (result error) {
	// The disk may hold a backup from an earlier attempt.
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("%s already exists, and a backup is never written over one", to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("look at %s: %w", to, err)
	}

	absolute, err := filepath.Abs(from)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", from, err)
	}

	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}

	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return fmt.Errorf("open %s read-only: %w", from, err)
	}
	defer func() { _ = db.Close() }()

	dir, err := os.MkdirTemp(filepath.Dir(to), ".distributed-doctor-backup-*")
	if err != nil {
		return fmt.Errorf("stage the backup beside %s: %w", to, err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			result = errors.Join(result, fmt.Errorf("remove the backup staging directory: %w", err))
		}
	}()
	staged := filepath.Join(dir, "hub.db")

	// The destination is a literal in the statement: VACUUM INTO takes no
	// parameter. Quoted the SQL way, so a path with a quote in it is a
	// path and not the end of the string.
	statement := "VACUUM INTO '" + strings.ReplaceAll(staged, "'", "''") + "'"
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("back %s up to %s: %w", from, to, err)
	}

	// The staging directory is private; tighten the snapshot before it is
	// visible under its final name, regardless of the caller's umask.
	if err := os.Chmod(staged, 0o600); err != nil {
		return fmt.Errorf("set the mode of %s: %w", to, err)
	}
	if err := os.Link(staged, to); err != nil {
		return fmt.Errorf("publish the backup at %s without overwriting: %w", to, err)
	}

	return nil
}
