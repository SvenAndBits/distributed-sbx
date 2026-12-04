// Command distributed-claude-desktop lists a hub's topics as SSH hosts in
// Claude Desktop and carries each SSH connection to a topic through the hub
// (ADR 0061).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/claudedesktop"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	command := newCommand(os.Stdin, os.Stdout, os.Stderr)
	command.SetContext(ctx)
	if err := command.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "distributed-claude-desktop:", err)
		return 1
	}
	return 0
}

func newCommand(stdin io.Reader, stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use: "distributed-claude-desktop", Version: version,
		Short:        "List the hub's topics as SSH hosts in Claude Desktop",
		SilenceUsage: true, SilenceErrors: true,
	}
	// The bare version, as the daemons print it: the doctor compares the lines.
	root.SetVersionTemplate("{{.Version}}\n")
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	warn := func(message string) { _, _ = fmt.Fprintln(stderr, message) } // a lost warning on a closed stderr changes nothing

	var hub string
	login := &cobra.Command{
		Use: "login", Short: "Log in to the hub with its password and add the Include block to ~/.ssh/config", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := defaultPaths()
			if err != nil {
				return err
			}
			password := func() (string, error) { return setup.AskSecret(stdin, stderr, "Hub password: ") }
			creds, err := claudedesktop.Login(cmd.Context(), paths, hub, password, time.Now(), warn)
			if err != nil {
				return fmt.Errorf("log in: %w", err)
			}
			if _, err := fmt.Fprintf(stdout, "Logged in to %s until %s.\n", creds.Hub, creds.Expires.Local().Format("2006-01-02 15:04")); err != nil {
				return fmt.Errorf("write the result: %w", err)
			}
			return nil
		},
	}
	login.Flags().StringVar(&hub, "hub", "", "the hub's URL, such as https://hub.example.com")
	_ = login.MarkFlagRequired("hub")

	logout := &cobra.Command{
		Use: "logout", Short: "Close the hub session and remove everything the helper wrote", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := defaultPaths()
			if err != nil {
				return err
			}
			if err := claudedesktop.Logout(cmd.Context(), paths, warn); err != nil {
				return fmt.Errorf("log out: %w", err)
			}
			if _, err := fmt.Fprintln(stdout, "Logged out."); err != nil {
				return fmt.Errorf("write the result: %w", err)
			}
			return nil
		},
	}

	var sshUser string
	connect := &cobra.Command{
		Use: "connect <topicId>", Short: "Carry an SSH connection to a topic (the SSH ProxyCommand)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			paths, err := defaultPaths()
			if err != nil {
				return err
			}
			// Standard output carries the SSH stream and nothing else.
			return claudedesktop.Connect(cmd.Context(), paths, args[0], sshUser, stdin, stdout)
		},
	}
	connect.Flags().StringVar(&sshUser, "user", "", "the user ssh logs in as (%r)")

	sync := &cobra.Command{
		Use: "sync", Short: "Keep the SSH hosts in step with the hub's topics (runs as a service)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := defaultPaths()
			if err != nil {
				return err
			}
			executable, err := os.Executable()
			if err != nil {
				return fmt.Errorf("find this program's path: %w", err)
			}
			syncer := &claudedesktop.Syncer{Paths: paths, Executable: executable, Logger: slog.New(slog.NewTextHandler(stderr, nil))}
			return syncer.Run(cmd.Context())
		},
	}

	var asJSON bool
	status := &cobra.Command{
		Use: "status", Short: "Show the hub login and what the helper has written", Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			paths, err := defaultPaths()
			if err != nil {
				return err
			}
			state, err := claudedesktop.ReadStatus(paths, time.Now())
			if errors.Is(err, claudedesktop.ErrNotLoggedIn) && asJSON {
				_ = json.NewEncoder(stdout).Encode(struct { // the exit status reports the state on its own
					LoggedIn bool `json:"loggedIn"`
				}{})
			}
			if err != nil {
				return fmt.Errorf("read the status: %w", err)
			}
			if asJSON {
				if err := json.NewEncoder(stdout).Encode(struct {
					LoggedIn bool `json:"loggedIn"`
					claudedesktop.Status
				}{!state.Expired, state}); err != nil {
					return fmt.Errorf("write the status: %w", err)
				}
			} else if err := printStatus(stdout, state); err != nil {
				return err
			}
			if state.Expired {
				return errors.New("the hub login has expired: run distributed-claude-desktop login")
			}
			return nil
		},
	}
	status.Flags().BoolVar(&asJSON, "json", false, "print the status as JSON")

	root.AddCommand(login, logout, connect, sync, status)
	return root
}

// defaultPaths locates the helper's files.
func defaultPaths() (claudedesktop.Paths, error) {
	paths, err := claudedesktop.DefaultPaths()
	if err != nil {
		return claudedesktop.Paths{}, fmt.Errorf("locate the helper's files: %w", err)
	}
	return paths, nil
}

func printStatus(out io.Writer, state claudedesktop.Status) error {
	expiry := state.Expires.Local().Format("2006-01-02 15:04")
	if state.Expired {
		expiry += " (expired)"
	}
	include := "no"
	if state.Include {
		include = "yes"
	}
	if _, err := fmt.Fprintf(out, "Hub:            %s\nLogin expires:  %s\nSynced topics:  %d\nInclude block:  %s\n", state.Hub, expiry, state.Topics, include); err != nil {
		return fmt.Errorf("write the status: %w", err)
	}
	return nil
}
