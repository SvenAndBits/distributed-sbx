package setup

import (
	"fmt"
	"os"
	"sort"

	"github.com/spf13/cobra"
)

// EnvFileFlag names the environment file `serve` reads, on both daemons.
//
// It is how a Homebrew service is configured: launchd carries the fixed
// environment the formula gives it, so the formula's `service` passes this
// flag with the same user-scope file `setup` writes, and a release that
// replaces the formula leaves the configuration where it was.
const EnvFileFlag = "env-file"

// LoadEnv puts the settings an environment file makes into this process's
// environment, where every flag default and everything else the daemon reads
// finds them — the same place systemd's EnvironmentFile puts them.
//
// A variable already set to something wins over the file, so an explicit
// environment still says what it always said; an explicit flag wins over both.
// A file that is not there is no settings, as ReadEnv says: a Homebrew service
// starts before anybody has run `setup`.
func LoadEnv(path string) error {
	values, err := ReadEnv(path)
	if err != nil {
		return err
	}

	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		if os.Getenv(name) != "" {
			continue
		}
		if err := os.Setenv(name, values[name]); err != nil {
			return fmt.Errorf("set %s from %s: %w", name, path, err)
		}
	}

	return nil
}

// LoadServeEnv loads the file `serve --env-file` names, before the command tree
// that will run reads its defaults from the environment.
//
// parse is a tree built only to find the flag. Both daemons declare their flags'
// defaults from the environment as the tree is built, so the file has to be in
// the environment before the tree that runs exists — and parsing that tree's
// own flags twice would append a repeatable flag's values to themselves.
func LoadServeEnv(parse *cobra.Command, args []string) error {
	serve, rest, err := parse.Find(args)
	if err != nil || serve.Name() != "serve" {
		// Anything but `serve` reads no file, and a command that could not be
		// found is reported by the tree that runs, in its own words.
		return nil //nolint:nilerr // see above
	}
	if err := serve.ParseFlags(rest); err != nil {
		// The same: a flag that does not parse is the real parse's to report.
		return nil //nolint:nilerr // see above
	}

	path, err := serve.Flags().GetString(EnvFileFlag)
	if err != nil {
		return fmt.Errorf("read --%s: %w", EnvFileFlag, err)
	}
	if path == "" {
		return nil
	}

	return LoadEnv(path)
}
