package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/logging"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The command tree this binary answers, which is the shape the node daemon has
// too.
//
// Flags are `--flag`: pflag reads a single dash as a cluster of shorthands, so
// `-db` is `-d -b` and not the database. No shorthands are declared, including
// for `--version`, which cobra would otherwise give a `-v` nobody chose.
//
// `reset` is a verb rather than a flag because it is the one thing this binary
// does that destroys something, and a flag beside `--addr` is a flag somebody
// adds to a unit file by accident.
//
// A malformed TTL in the environment is no reason to refuse a reset or a new
// password. That does not fall out of the tree: `newServeCommand` is built on
// every invocation, so `envDuration` runs whatever verb was asked for. What
// keeps the other verbs working is that its error is carried to `serve`'s RunE
// and returned there rather than here — see below, and the test that holds both
// halves of it.
func newRoot(stdout, stderr io.Writer, stdin io.Reader) *cobra.Command {
	root := &cobra.Command{
		Use:   "distributed-hubd",
		Short: "The distributed-sbx hub daemon",
		Long: "The distributed-sbx hub daemon. It holds the operator, the fleet and the\n" +
			"work, and answers the web app.",

		// The error goes back to main, which prints it once with the binary's
		// name in front. Usage belongs to `--help`, not to the tail of a
		// failure.
		SilenceUsage:  true,
		SilenceErrors: true,

		// Declared rather than left to cobra, which adds a `-v` shorthand when
		// nothing else has taken it.
		Version: version,
	}
	root.Flags().Bool("version", false, "print version and exit")
	root.SetVersionTemplate("{{.Version}}\n")

	root.AddCommand(
		newServeCommand(stdout),
		newResetCommand(stdout),
		newSetupCommand(setup.Host{}, stdout),
		newPasswordCommand(setup.Host{}, stdout, stderr, stdin),
		newRecoverCommand(setup.Host{}, stdout, stderr, stdin),
	)

	return root
}

// newServeCommand runs the hub. Every flag can also be given in the
// environment, because a packaged hub is configured by an `EnvironmentFile`
// its unit reads, or, under Homebrew, by the --env-file its service passes.
func newServeCommand(stdout io.Writer) *cobra.Command {
	var (
		opts      options
		origins   string
		publicURL string
		nodeTTL   time.Duration
		logLevel  string
	)

	// Read before the flag is declared, because it is its default. A bad value
	// stops the daemon rather than being rounded off to the built-in one, and
	// it is returned from RunE because this is where the tree is assembled: the
	// other verbs are built in the same breath and none of them should care
	// what the daemon's environment says about a TTL.
	nodeTTLDefault, ttlErr := envDuration("DISTRIBUTED_NODE_TTL", nodes.DefaultTTL)
	fleetDefault, fleetErr := envDuration("DISTRIBUTED_FLEET_APPROVAL_LIFETIME", store.DefaultFleetApprovalLifetime)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the hub daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := logging.Setup(logLevel); err != nil {
				return err //nolint:wrapcheck // already a finished sentence about the flag
			}
			if ttlErr != nil {
				return ttlErr
			}
			if fleetErr != nil {
				return fleetErr
			}
			// Caller validation: the node waits 100 seconds for an approval response.
			if opts.fleetApprovalLifetime <= 0 || opts.fleetApprovalLifetime > store.DefaultFleetApprovalLifetime {
				return fmt.Errorf("--fleet-approval-lifetime (or DISTRIBUTED_FLEET_APPROVAL_LIFETIME) must be positive and at most %s, got %s", store.DefaultFleetApprovalLifetime, opts.fleetApprovalLifetime)
			}

			opts.origins = list(origins)
			opts.publicURL = strings.TrimSuffix(publicURL, "/")
			opts.nodeTTL = nodeTTL

			return serve(cmd.Context(), opts, stdout)
		},
	}

	f := cmd.Flags()
	// 29300 rather than something memorable: a hub usually runs on a machine
	// somebody also develops on, and the ports a dev server reaches for first —
	// 3000, 8080, 8000 — are the ports it used to lose.
	//
	// Below 32768 as well, which is the awkward half of the choice. The obvious
	// place for a port nobody else wants is the 49152+ dynamic range, and that
	// is exactly where Linux hands out ephemeral ports from: the default
	// `net.ipv4.ip_local_port_range` is 32768-60999, so a daemon parked up there
	// loses its bind to an outbound socket that happened to be holding the port
	// at restart. Intermittently, on a machine that has been up for a while,
	// which is the worst version of this bug. 29300 and the node's 29777 are
	// under that floor on Linux and under macOS's 49152 one too.
	//
	// Below the floor there is no range that is reserved from everything, so
	// this is a bet on 293xx being quiet rather than a guarantee. --addr and
	// DISTRIBUTED_ADDR are the answer when the bet is wrong on some machine.
	f.StringVar(&opts.addr, "addr", env("DISTRIBUTED_ADDR", api.DefaultAddr),
		"address to serve the hub API on")
	f.StringVar(&opts.db, "db", env("DISTRIBUTED_DB", defaultDatabasePath()),
		"where the hub keeps its database")
	f.StringVar(&opts.dataDir, "data-dir", os.Getenv("DISTRIBUTED_DATA_DIR"),
		"where the hub keeps its encryption key files; the database's directory unless set")
	f.StringVar(&opts.dekFile, "dek-file", env("DISTRIBUTED_HUB_DEK", dekFileDefault()),
		"file holding the plaintext data encryption key; empty or absent runs without one")
	f.StringVar(&origins, "origins", os.Getenv("DISTRIBUTED_ORIGINS"),
		"comma-separated browser origins of a self-served web bundle build, e.g. http://localhost:5173; the desktop app needs none")
	f.StringVar(&publicURL, "public-url", os.Getenv("DISTRIBUTED_PUBLIC_URL"),
		"where this hub answers from outside, e.g. https://hub.example")
	f.StringVar(&opts.relay.Host, "relay-host", os.Getenv("DISTRIBUTED_RELAY_HOST"),
		"isolated relay DNS name with optional public port; empty disables relay")
	f.StringVar(&opts.relay.Scheme, "relay-scheme", env("DISTRIBUTED_RELAY_SCHEME", relay.DefaultScheme),
		"browser-facing relay scheme: https, or http for .localhost only")
	f.StringVar(&opts.relayListen, "relay-listen", os.Getenv("DISTRIBUTED_RELAY_LISTEN"),
		"optional direct TLS listener for declared relay names, e.g. 127.0.0.1:29301")
	f.StringVar(&opts.tunnelHost, "tunnel-host", env("DISTRIBUTED_TUNNEL_HOST", "127.0.0.1"),
		"interface a node's tunnel port binds to")
	f.StringVar(&opts.githubAPI, "github-api", env("DISTRIBUTED_GITHUB_API", api.GithubAPI),
		"where GitHub's REST API is, for GitHub Enterprise")
	f.StringSliceVar(&opts.registryOrigins, "registry-origin", envList("DISTRIBUTED_REGISTRY_ORIGINS"),
		"where a registry host's API answers, as host=origin; repeatable")
	f.StringVar(&opts.githubWeb, "github-web", env("DISTRIBUTED_GITHUB_WEB", api.GithubWeb),
		"where GitHub's OAuth endpoints are, for GitHub Enterprise")
	f.StringVar(&opts.githubClientID, "github-client-id",
		env("DISTRIBUTED_GITHUB_CLIENT_ID", api.GithubClientID),
		"OAuth app to authorize as; empty offers only pasting a token")
	f.DurationVar(&nodeTTL, "node-ttl", nodeTTLDefault,
		"how long a node may be unheard from before the hub forgets it")
	f.DurationVar(&opts.fleetApprovalLifetime, "fleet-approval-lifetime", fleetDefault,
		"how long a Fleet authentication approval remains pending; positive and at most 90s")
	f.StringVar(&logLevel, "log-level", env("DISTRIBUTED_LOG", "info"),
		"how much to log: debug, info, warn or error")
	// Read before this tree is built, by setup.LoadServeEnv; declared here so
	// the parse accepts it and `serve --help` says what it is.
	f.String(setup.EnvFileFlag, "",
		"file of NAME=value settings the flags above default from; the environment and the flags win over it")

	return cmd
}

// newResetCommand deletes this hub's database.
func newResetCommand(stdout io.Writer) *cobra.Command {
	var db string

	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Delete this hub's database",
		Long: "Deletes this hub's database:\n" +
			"the operator, the nodes and all the work.\n" +
			"Stop the daemon first, and reset each node as well.",

		// A path after the word is the natural mistake — every example of this
		// command is written without one — and taking it silently would delete
		// the default database while the operator watched a path they named go
		// untouched. The one command here that destroys something is the one
		// that must not guess.
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unexpected arguments: %v (the database is named with --db)",
					args)
			}

			return nil
		},
		RunE: func(_ *cobra.Command, _ []string) error {
			return reset(db, stdout)
		},
	}

	cmd.Flags().StringVar(&db, "db", env("DISTRIBUTED_DB", defaultDatabasePath()),
		"the database to delete")

	return cmd
}

// newSetupCommand writes this machine's configuration and starts the daemon. It
// takes the machine so that the checking can be exercised without one — a test
// of "this is refused" must not depend on the refusal to keep it from writing
// /etc and running systemctl.
func newSetupCommand(host setup.Host, stdout io.Writer) *cobra.Command {
	var origins, publicURL, addr, db, dataDir, service, relayHost, relayScheme, relayListen string

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Configure this machine and start the daemon",
		Long: "Writes what was given into this machine's hubd.env, then enables and\n" +
			"starts the unit. Set or recover its password with `distributed-hubd password`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Checked here rather than met at the first login. An origin with a
			// path on it, or a scheme the browser will never send, is a hub that
			// comes up looking healthy and answers no browser at all — which is
			// exactly the failure the daemon already refuses to start with,
			// moved to where somebody is watching.
			if origins != "" {
				if err := (auth.Config{Origins: list(origins)}).Check(); err != nil {
					return fmt.Errorf("origins: %w", err)
				}
			}

			// A relative path written here would be refused by the unit's
			// first serve; refuse it where the operator is still looking.
			if db != "" {
				if err := requireAbsoluteDatabase(db); err != nil {
					return err
				}
			}
			if dataDir != "" {
				if _, err := dataDirectory(dataDir, ""); err != nil {
					return err
				}
			}

			// Only what was given: a flag left alone leaves that setting as it
			// is, which is what makes this safe to run twice.
			settings := map[string]string{}
			for key, value := range map[string]string{
				"DISTRIBUTED_ORIGINS":      origins,
				"DISTRIBUTED_PUBLIC_URL":   strings.TrimSuffix(publicURL, "/"),
				"DISTRIBUTED_ADDR":         addr,
				"DISTRIBUTED_DB":           db,
				"DISTRIBUTED_DATA_DIR":     dataDir,
				"DISTRIBUTED_RELAY_HOST":   relayHost,
				"DISTRIBUTED_RELAY_SCHEME": relayScheme,
				"DISTRIBUTED_RELAY_LISTEN": relayListen,
			} {
				if value != "" {
					settings[key] = value
				}
			}
			// Explicit empty relay-host turns the optional feature off.
			if cmd.Flags().Changed("relay-host") {
				settings["DISTRIBUTED_RELAY_HOST"] = relayHost
			}
			if cmd.Flags().Changed("relay-listen") {
				settings["DISTRIBUTED_RELAY_LISTEN"] = relayListen
			}

			return runSetupHub(cmd.Context(), setup.Scope(service), settings, host, stdout)
		},
	}

	f := cmd.Flags()
	f.StringVar(&origins, "origins", "",
		"comma-separated browser origins of a self-served web bundle build, e.g. http://localhost:5173; the desktop app needs none")
	f.StringVar(&publicURL, "public-url", "",
		"where this hub answers from outside, e.g. https://hub.example")
	f.StringVar(&addr, "addr", "", "address to serve the hub API on")
	f.StringVar(&relayHost, "relay-host", "", "relay DNS authority with optional public port; empty disables relay")
	f.StringVar(&relayScheme, "relay-scheme", "", "browser-facing relay scheme: https or local http")
	f.StringVar(&relayListen, "relay-listen", "", "direct relay TLS listen address; empty disables this listener")
	f.StringVar(&db, "db", "", "where the hub keeps its database")
	f.StringVar(&dataDir, "data-dir", "",
		"where the hub keeps its encryption key files; the database's directory unless set")
	f.StringVar(&service, "service", "", "which installed daemon to configure: system or user")

	return cmd
}

// newPasswordCommand sets the operator's password.
func newPasswordCommand(
	host setup.Host, stdout, stderr io.Writer, stdin io.Reader,
) *cobra.Command {
	var (
		asked   hubPaths
		service string
	)

	cmd := &cobra.Command{
		Use:   "password",
		Short: "Set the operator's password",
		Long: "Sets the operator's password, read from the terminal or from stdin.\n" +
			"Never from an argument: everything on a machine can read another\n" +
			"process's argv, and this is the secret that opens the whole fleet.",

		// Which is why an argument is refused by name rather than ignored. The
		// operator who typed the password after the word has published it to
		// every process on the machine, and needs to be told that rather than
		// left thinking it was set.
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unexpected arguments: %v (the database is named with --db)",
					args)
			}

			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return setPassword(cmd.Context(), asked, setup.Scope(service), host, stdout, stderr, stdin)
		},
	}

	f := cmd.Flags()
	// No default on db. Which database this hub keeps is a thing the packaged
	// daemon is told in its environment file, and `sudo` does not read that file
	// — so a default of "$HOME/.distributed/hub.db" would quietly make a second,
	// empty database under /root, set a password on that, and report success
	// while the running hub kept the password the operator had lost. See
	// databaseFor.
	f.StringVar(&asked.db, "db", "", "the database whose password to set")
	f.StringVar(&asked.dataDir, "data-dir", "", "the hub's data directory; the database's directory unless set")
	f.StringVar(&service, "service", "", "which installed daemon to configure: system or user")

	return cmd
}
