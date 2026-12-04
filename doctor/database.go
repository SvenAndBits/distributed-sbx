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

	_ "modernc.org/sqlite" // the driver, registered as "sqlite", as hubd/store does

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The hub's database is the one thing on any of these machines that cannot be
// recreated: a linked account, an enrolled fleet, and archived topics. So the
// doctor's interest in it is narrow and specific — is it there, is it a
// database, and what schema is it at compared with the binary that will open
// it next.
//
// That last one is the check worth having. hubd refuses a database from a newer
// hubd rather than opening it, which is right and is also a daemon that will
// not start with a message an operator has to go looking for. Asked here, ahead
// of an upgrade, it is a sentence before the fact instead of a failure after
// it.
//
// It is opened read-only and nothing here writes. The doctor never migrates:
// migrations are an ordered list owned by hubd, applied exactly once by the
// daemon itself, and a second program that could advance them would be a second
// program that could get them wrong.

// hubdDatabaseChecks are about the file hubd keeps its state in.
func hubdDatabaseChecks(ctx context.Context, m Machine, installation Installation) []Result {
	const check = "hubd.database.schema"

	service := installation.Service
	if service == nil || service.Active == "" {
		return nil
	}

	expected := store.SchemaVersion()
	rule := fmt.Sprintf("the database is at or below the schema this hubd knows, which is %d", expected)

	// With the file unread, `databaseFor` sees no DISTRIBUTED_DB and a
	// user-scope hub falls through to the daemon's own default — a pass about a
	// state nobody looked at. The configuration check says why it was unread.
	if service.EnvTrouble != "" {
		return nil
	}

	path, trouble := m.databaseFor(service)
	if trouble != "" {
		// Not a default, and this is the one place it would have been tempting
		// to invent one. hubd has no built-in system-scope database path on
		// purpose: `databaseFor` in hubd's own setup explains that falling back
		// to a home directory there names root's, and the daemon refuses to
		// serve with nothing set. So a system hub with nothing set is a hub that
		// does not start, and a doctor that filled in a plausible path would
		// report "no database yet, hubd makes one at its first start" about a
		// daemon that is never going to have a first start.
		return []Result{fail(
			Hubd, check, trouble,
			"the hub is told where to keep its database",
			&Repair{
				What: fmt.Sprintf("name the database this hub keeps its state in, with `distributed-hubd setup --service %s --db`",
					service.Active),
				NeedsPrivilege: service.Active == setup.System,
			},
		)}
	}

	switch _, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		// Not a fault. A hub that has been installed and never started has no
		// database yet, and the daemon makes one on its first run.
		return []Result{pass(
			Hubd, check,
			fmt.Sprintf("There is no database at %s yet; the hub creates one when it first starts.", path),
			rule,
		)}
	case err != nil:
		return []Result{fail(Hubd, check,
			fmt.Sprintf("The database %s could not be looked at: %s.", path, err), rule, nil)}
	}

	applied, foreign, err := schemaVersion(ctx, path)
	if err != nil {
		return []Result{fail(
			Hubd, check,
			fmt.Sprintf("The database %s could not be read: %s.", path, err),
			rule,
			nil,
			"a hub whose database cannot be opened does not start, and this file is the only copy of what it knows",
		)}
	}

	switch {
	case foreign:
		return []Result{fail(
			Hubd, check,
			fmt.Sprintf("The database %s was not created by distributed-sbx hubd, and this hub refuses to open it: it needs a fresh database.", path),
			rule,
			&Repair{
				What:           "move " + path + " aside and start the hub again; it creates a fresh database",
				NeedsPrivilege: service.Active == setup.System,
				EndsTerminals:  true,
			},
		)}
	case applied > expected:
		return []Result{fail(
			Hubd, check,
			fmt.Sprintf("The database %s was written by a newer hub: it is at schema %d, and this hub knows %d.", path, applied, expected),
			rule,
			&Repair{
				What: "put the newer hubd back, through " + string(installation.Owner) +
					"; a database is never downgraded, and this one holds the only copy of the fleet." +
					" There is no down path in the migration list and none is coming",
				NeedsPrivilege: installation.OwnerNeedsPrivilege(),
				EndsTerminals:  true,
			},
		)}
	case applied < expected:
		return []Result{warn(
			Hubd, check,
			fmt.Sprintf("Starting this hub will migrate the database %s from schema %d to %d.", path, applied, expected),
			rule,
			backupRepair(service.Active),
			fmt.Sprintf("%d migration(s) would be applied at the next start", expected-applied),
		)}
	}

	return []Result{pass(
		Hubd, check,
		fmt.Sprintf("The database %s is at schema %d, which this hub knows.", path, applied),
		rule,
	)}
}

// schemaVersion is the migration count a database has had applied, which is
// what `PRAGMA user_version` counts, and whether hubd refuses it as a database
// its migrations did not create (store.ForeignSchema).
//
// Read through the driver rather than out of the file header, where the number
// also sits at a known offset. The header would be wrong exactly when it
// matters: the database runs in WAL mode, so a migration committed and not yet
// checkpointed lives in the -wal file and the header still says the old number
// — which would have the doctor report a hub as needing a migration it has
// already applied.
//
// Read-only, and that is in the DSN rather than a promise: nothing this program
// does can advance a schema, and `mode=ro` is what makes that true rather than
// intended.
func schemaVersion(ctx context.Context, path string) (int, bool, error) {
	// Built rather than concatenated. A path holding a `?` or a `#` would
	// otherwise end the path and start a query string, and the open would
	// succeed against a different file than the one being reported on.
	// Absolute first: url.URL renders a relative path as `file://hub.db`, where
	// SQLite reads `hub.db` as the authority and opens nothing. os.Stat accepted
	// the relative path a few lines above, so this would report "could not be
	// read as a database" about one that had just been found.
	absolute, err := filepath.Abs(path)
	if err != nil {
		return 0, false, fmt.Errorf("resolve %s: %w", path, err)
	}

	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}

	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return 0, false, fmt.Errorf("open %s read-only: %w", path, err)
	}
	defer func() { _ = db.Close() }()

	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, false, fmt.Errorf("read the schema version of %s: %w", path, err)
	}
	var id int64
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id); err != nil {
		return 0, false, fmt.Errorf("read the application id of %s: %w", path, err)
	}
	var objects int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil {
		return 0, false, fmt.Errorf("read the schema of %s: %w", path, err)
	}

	return version, store.ForeignSchema(version, id, objects), nil
}

// databaseFor is the database this hub keeps its state in, or the sentence
// saying there is not one.
//
// It mirrors hubd's own resolution and stops exactly where hubd stops. The
// environment file first; then, for a user-scope hub only, the daemon's own
// default under the home it actually runs as — which is the right answer there
// rather than a guess, because that daemon resolves the same path from the same
// home. For the system scope there is no third step: hubd deliberately has
// none, and inventing one here would put the doctor's answer and the daemon's
// behaviour out of step in the direction that reads as healthy.
func (m Machine) databaseFor(service *Service) (string, string) {
	if path := service.Env["DISTRIBUTED_DB"]; path != "" {
		return path, ""
	}

	if service.Active == setup.System {
		return "", fmt.Sprintf(
			"%s does not set DISTRIBUTED_DB, and a system hub has no default, so it will not start.", service.EnvPath,
		)
	}

	path, err := m.userDatabase()
	if err != nil {
		return "", "The hub names no database, and its home directory could not be found: " + err.Error() + "."
	}

	return path, ""
}

// userDatabase is where a hub running as the operator keeps its database when
// nothing names one: the daemon's own default under the operator's home, which
// is also where the Homebrew service leaves it on macOS.
func (m Machine) userDatabase() (string, error) {
	home, err := m.home()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, ".distributed", "hub.db"), nil
}

// home is the operator's home directory, as the Host knows it.
//
// Through EnvPath, which is <home>/.config/distributed/<env> — derived rather
// than rebuilt, so a test says where home is in one place and every path
// under it follows.
func (m Machine) home() (string, error) {
	env, err := m.Host.EnvPath(setup.Hub, setup.User)
	if err != nil {
		return "", fmt.Errorf("find the operator's home: %w", err)
	}

	return filepath.Dir(filepath.Dir(filepath.Dir(env))), nil
}

// backupRepair backs a database up before a migration.
//
// Not `cp`. hubd keeps the database in WAL mode, so a copy of the file taken
// while the hub is up has no tables in it; the doctor's own repair goes through
// SQLite for that reason, so there is no line to give for it: fix makes it,
// and where fix cannot, What says what has to happen.
func backupRepair(scope setup.Scope) *Repair {
	return &Repair{
		What:           "back the database up before starting the newer hubd; migrations have no down path",
		NeedsPrivilege: scope == setup.System,
		Remedy:         BackUpDatabase,
	}
}
