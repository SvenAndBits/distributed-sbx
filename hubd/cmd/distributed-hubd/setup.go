package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Setting a hub up used to be four steps and a `journalctl | grep`: edit an
// environment file for two settings that have no defaults, enable the unit,
// start it, and then go and find the password it printed once on the way up.
//
// It is one command now, and it is the same command the node has — there is no
// reason for two daemons in one product to be installed two different ways. The
// password is a second command, `distributed-hubd password`, because a password
// an operator can set is a password an operator can also recover, and until now
// losing one meant `distributed-hubd reset` and the fleet with it.

// runSetupHub is what `setup` does, with the machine named so it can be
// exercised against a temporary directory and a recorded systemctl.
func runSetupHub(
	ctx context.Context, service setup.Scope,
	settings map[string]string, host setup.Host, stdout io.Writer,
) error {
	chosen, err := host.Choose(ctx, setup.Hub, service)
	if err != nil {
		return fmt.Errorf("choose this machine's daemon: %w", err)
	}
	scope := chosen.Scope
	path, err := host.EnvPath(setup.Hub, scope)
	if err != nil {
		return fmt.Errorf("find the configuration: %w", err)
	}
	configured, err := setup.ReadEnv(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	// Validate the effective configuration, including unchanged settings, before
	// altering an operator's file or starting its service.
	for key, value := range settings {
		configured[key] = value
	}
	// A relative data directory already in the file would reach the encryption
	// bootstrap below and be refused only by the unit's first serve.
	if dir := configured["DISTRIBUTED_DATA_DIR"]; dir != "" {
		if _, err := dataDirectory(dir, ""); err != nil {
			return err
		}
	}
	scheme := configured["DISTRIBUTED_RELAY_SCHEME"]
	if scheme == "" {
		scheme = relay.DefaultScheme
	}
	relayConfig := relay.Config{Host: configured["DISTRIBUTED_RELAY_HOST"], Scheme: scheme}
	if err := relayConfig.Check(configured["DISTRIBUTED_PUBLIC_URL"], list(configured["DISTRIBUTED_ORIGINS"])); err != nil {
		return fmt.Errorf("relay configuration: %w", err)
	}
	if err := relayConfig.CheckListener(configured["DISTRIBUTED_RELAY_LISTEN"]); err != nil {
		return fmt.Errorf("relay listener configuration: %w", err)
	}
	if err := setup.Explain(chosen, setup.Hub, stdout); err != nil {
		return fmt.Errorf("explain daemon scope: %w", err)
	}
	if err := explainRecordedSettings(host, scope, configured, settings, stdout); err != nil {
		return err
	}
	if err := setup.WriteIn(host, setup.Hub, scope, settings, stdout); err != nil {
		return fmt.Errorf("write this machine's configuration: %w", err)
	}

	// Encryption at rest is bootstrapped by one of two hooks, one per platform,
	// and both run before the hub starts so it comes up holding its key. Linux
	// has to seal the DEK, point the unit at it and reload systemd before
	// `enable --now`; macOS mints the DEK, wraps it to a key in the operator's
	// login Keychain, lays down the recovery keyslot and prints the recovery
	// code once, and the restart below is the hub's first read of it. Each is a
	// no-op on the other's platform, and each says so at itself.
	//
	// The TPM one fails setup on a host with no TPM2, which is the operator's
	// TPM-only decision, so it runs ahead of the unit.
	if err := bootstrapEncryption(ctx, host, scope, configuredDataDir(configured), stdout); err != nil {
		return err
	}
	if err := bootstrapHubEncryption(host, configured, stdout); err != nil {
		return fmt.Errorf("bootstrap encryption at rest: %w", err)
	}

	if err := setup.Control(ctx, host, setup.Hub, scope, setup.Enable, stdout); err != nil {
		return fmt.Errorf("start the hub: %w", err)
	}

	return nil
}

// explainRecordedSettings says that the hub records the settings setup can
// set — public URL, relay host and scheme, origins — on its first start, so an
// operator sees it before choosing them. The hub is new when no database exists
// at the path its configuration names, or at the user hub's default path. A
// system hub whose configuration names no database cannot be told apart from a
// new one, so it is told whenever one of those settings is given.
func explainRecordedSettings(
	host setup.Host, scope setup.Scope, configured, settings map[string]string, stdout io.Writer,
) error {
	db := configured["DISTRIBUTED_DB"]
	if db == "" && scope == setup.User {
		var err error
		if db, err = userDatabasePath(host); err != nil {
			return err
		}
	}

	if db != "" {
		_, err := os.Stat(db)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("look for the database at %s: %w", db, err)
		}
	} else {
		given := false
		for _, key := range []string{"DISTRIBUTED_PUBLIC_URL", "DISTRIBUTED_RELAY_HOST", "DISTRIBUTED_RELAY_SCHEME", "DISTRIBUTED_ORIGINS"} {
			if _, ok := settings[key]; ok {
				given = true
			}
		}
		if !given {
			return nil
		}
	}

	return write(stdout, "The public URL, relay host and scheme, and origins are recorded on the "+
		"hub's first start and cannot be changed later for this database.\n")
}

// configuredDataDir is the data directory a hub configuration names: its
// DISTRIBUTED_DATA_DIR, or the directory of its DISTRIBUTED_DB, or "" when it
// names neither.
func configuredDataDir(configured map[string]string) string {
	if dir := configured["DISTRIBUTED_DATA_DIR"]; dir != "" {
		return dir
	}
	if db := configured["DISTRIBUTED_DB"]; db != "" {
		return filepath.Dir(db)
	}

	return ""
}

// password sets the operator's password.
//
// It exists because until now there was no way to change or recover one. The hub
// mints a password on its first start and prints it once; losing it meant
// `distributed-hubd reset`, which destroys the fleet along with it. That is a
// defensible trade while the password is typed into a browser once and never
// again. It stops being one the moment enrolling a machine asks for it.
//
// It asks for no old password, and could not usefully: anybody who can run this
// can already run `distributed-hubd reset` against the same file. What guards
// the database is the filesystem.
// setPassword is what `password` does, with the machine named so it can be
// exercised against a temporary directory.
func setPassword(
	ctx context.Context, asked hubPaths, service setup.Scope, host setup.Host,
	stdout, stderr io.Writer, stdin io.Reader,
) error {
	paths, err := databaseFor(ctx, asked, service, host, stdout)
	if err != nil {
		return err
	}

	typed, err := setup.AskSecret(stdin, stderr, "a new password for this hub: ")
	if err != nil {
		return fmt.Errorf("ask for the new password: %w", err)
	}
	if typed == "" {
		return errNoPassword
	}

	// Hashed before the database is opened, because scrypt is deliberately slow
	// and there is no reason to hold the hub's own file open for a second of it.
	hashed, err := auth.HashPassword(typed)
	if err != nil {
		return fmt.Errorf("hash the password: %w", err)
	}

	// The daemon may be running. This is one row written in one transaction, and
	// the running hub reads the password afresh on every login, so the change
	// takes effect without a restart. Sessions already open stay open — the
	// operator changing their own password should not be logged out of the tab
	// they are doing it in.
	// Setting the password touches no encrypted secret, so this open needs no
	// data encryption key.
	hubStore, err := store.Open(ctx, paths.db, nil, store.DefaultFleetApprovalLifetime)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer hubStore.Close() //nolint:errcheck // the write is committed by the time this runs

	if err := hubStore.SetOperatorPassword(ctx, hashed); err != nil {
		return fmt.Errorf("set the password: %w", err)
	}

	return write(stdout, "the password of %s is set\n", paths.db)
}

// hubPaths are the database and the data directory a command works on.
type hubPaths struct {
	db      string
	dataDir string
}

// databaseFor is the database this command should open, and the data
// directory that goes with it.
//
// In order: what the operator said, what the environment says, and what the
// configured daemon's own environment file says. There is deliberately no
// built-in default at the end. `sudo distributed-hubd password` — which is what
// docs/manual-install.md, the postinstall script and the unit's own comment all tell an
// operator to run — does not load /etc/distributed/hubd.env, so falling back to
// "$HOME/.distributed/hub.db" would name root's home; SQLite would create the
// file, the migrations would run, a password would be set on an empty database
// and this would print success while the hub the operator is locked out of kept
// the password they had lost.
//
// The data directory follows the database: a --data-dir the operator gave
// wins, and otherwise it comes from the same source as the database, so a
// database named on the command line is never paired with another hub's data
// directory from the environment file. Unset, it is the database's directory,
// as the daemon resolves it.
//
// It refuses a database that is not there for the same reason. This command
// changes a hub's password; it does not make hubs, and a path that does not
// exist is a wrong path rather than a new one.
func databaseFor(
	ctx context.Context, asked hubPaths, service setup.Scope, host setup.Host, out io.Writer,
) (hubPaths, error) {
	db, dataDir := asked.db, asked.dataDir
	if db == "" {
		db = os.Getenv("DISTRIBUTED_DB")
		if db != "" && dataDir == "" {
			dataDir = os.Getenv("DISTRIBUTED_DATA_DIR")
		}
	}

	if db == "" {
		chosen, err := host.Choose(ctx, setup.Hub, service)
		if err != nil {
			return hubPaths{}, fmt.Errorf("decide which hub to open: %w", err)
		}
		// Said out loud here of all places: this command changes the password of
		// one hub, and picking the wrong one silently means an operator who
		// believes they have changed a password they have not.
		if err := setup.Explain(chosen, setup.Hub, out); err != nil {
			return hubPaths{}, fmt.Errorf("say which hub this is: %w", err)
		}

		path, err := host.EnvPath(setup.Hub, chosen.Scope)
		if err != nil {
			return hubPaths{}, fmt.Errorf("find the hub's configuration: %w", err)
		}
		configured, err := setup.ReadEnv(path)
		if err != nil {
			return hubPaths{}, fmt.Errorf("read %s: %w", path, err)
		}
		db = configured["DISTRIBUTED_DB"]
		if dataDir == "" {
			dataDir = configured["DISTRIBUTED_DATA_DIR"]
		}

		// And when that says nothing, the daemon's own default — but only for a
		// hub that runs as the person typing this. That is the whole distinction:
		// under the user unit, and under Homebrew, whose service reads the same
		// user-scope file, the daemon resolves this same path from this same
		// home directory, so it is the right answer rather than a guess. For the system hub it would be
		// root's home and nothing to do with the daemon, so there is no default
		// there at all.
		if db == "" && chosen.Scope == setup.User {
			db, err = userDatabasePath(host)
			if err != nil {
				return hubPaths{}, err
			}
		}
	}

	if db == "" {
		return hubPaths{}, errNoDatabase
	}

	// Whatever resolved it — the flag, the environment or the unit's own
	// configuration — the path has to be absolute: this opens the store, and a
	// relative one would do that wherever the command was run from rather than
	// where the daemon looks.
	if err := requireAbsoluteDatabase(db); err != nil {
		return hubPaths{}, err
	}
	dataDir, err := dataDirectory(dataDir, db)
	if err != nil {
		return hubPaths{}, err
	}

	if _, err := os.Stat(db); err != nil {
		return hubPaths{}, fmt.Errorf(
			"no database at %s, so there is no hub here whose password to set. "+
				"Name one with --db: %w", db, err,
		)
	}

	return hubPaths{db: db, dataDir: dataDir}, nil
}

// userDatabasePath is where a hub that runs as this operator keeps its database:
// the same path the daemon's own default resolves to, against the same home.
//
// Through the host rather than through os.UserHomeDir, so that a test naming a
// temporary home cannot reach — or rewrite the password of — a real hub in the
// developer's own home directory.
func userDatabasePath(host setup.Host) (string, error) {
	if host.Home == "" {
		return defaultDatabasePath(), nil
	}

	return filepath.Join(host.Home, ".distributed", "hub.db"), nil
}

// The two ways this command can be given nothing to work with. Both are what a
// unit file or a script makes of an unset variable, and neither should be
// rounded off into a default.
var (
	errNoDatabase = errors.New(
		"no database: this hub's own configuration does not name one, so name it with --db",
	)
	errNoPassword = errors.New("no password given, so nothing was changed")
)
