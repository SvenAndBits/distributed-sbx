//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"text/tabwriter"

	vaultexec "github.com/SvenAndBits/distributed-sbx/v2/vault/exec"
	"github.com/spf13/cobra"
)

// Set by the same release linker flags as the node package containing this tool.
var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	forward := make(chan os.Signal, 8)
	var received atomic.Int32
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		for {
			select {
			case sig := <-signals:
				received.CompareAndSwap(0, int32(sig.(syscall.Signal)))
				select {
				case forward <- sig:
					// Queue the original signal before cancelling I/O, so exec
					// forwards it rather than substituting SIGTERM.
					cancel()
				case <-finished:
					return
				}
			case <-finished:
				return
			}
		}
	}()
	command := newCommand(forward)
	command.SetIn(os.Stdin)
	command.SetOut(os.Stdout)
	command.SetErr(os.Stderr)
	command.SetContext(ctx)
	if err := command.Execute(); err != nil {
		var exit *commandExit
		if errors.As(err, &exit) {
			return exit.code
		}
		if ctx.Err() != nil && received.Load() != 0 {
			return 128 + int(received.Load())
		}
		fmt.Fprintln(os.Stderr, "distributed-vault:", err)
		return 1
	}
	return 0
}

type commandExit struct{ code int }

func (e *commandExit) Error() string { return "command exited unsuccessfully" }

func nodeClient() (*vaultexec.Client, error) {
	client, err := vaultexec.NewClient(os.Getenv("DISTRIBUTED_ENDPOINT"), os.Getenv("DISTRIBUTED_VAULT_TOKEN"))
	if err != nil {
		return nil, fmt.Errorf("connect to vault: %w", err)
	}
	return client, nil
}

type listedProfile struct {
	Name           string `json:"name"`
	ServiceAccount string `json:"serviceAccount"`
	DefaultProject string `json:"defaultProject,omitempty"`
}

func newCommand(signals <-chan os.Signal) *cobra.Command {
	root := &cobra.Command{Use: "distributed-vault", Version: version, Short: "Generate Terraform or use approved sandbox-topic credentials", SilenceUsage: true, SilenceErrors: true}
	var asJSON bool
	list := &cobra.Command{
		Use: "list", Short: "List the profiles this topic is granted", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := nodeClient()
			if err != nil {
				return err
			}
			grants, err := client.Profiles(cmd.Context())
			if err != nil {
				return fmt.Errorf("list profiles: %w", err)
			}
			profiles := make([]listedProfile, 0, len(grants))
			for _, grant := range grants {
				profiles = append(profiles, listedProfile{grant.Name, grant.GCP.ServiceAccount, grant.GCP.DefaultProject})
			}
			if asJSON {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					Profiles []listedProfile `json:"profiles"`
				}{profiles}); err != nil {
					return fmt.Errorf("write profile JSON: %w", err)
				}
				return nil
			}
			out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			if _, err := fmt.Fprintln(out, "PROFILE\tSERVICE ACCOUNT\tDEFAULT PROJECT"); err != nil {
				return fmt.Errorf("write profile header: %w", err)
			}
			for _, profile := range profiles {
				if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", profile.Name, profile.ServiceAccount, profile.DefaultProject); err != nil {
					return fmt.Errorf("write profile: %w", err)
				}
			}
			if err := out.Flush(); err != nil {
				return fmt.Errorf("flush profile list: %w", err)
			}
			return nil
		},
	}
	list.Flags().BoolVar(&asJSON, "json", false, "Print profile metadata as JSON")
	execute := &cobra.Command{
		Use: "exec <profile> -- <command> [args...]", Short: "Run with isolated, renewable credentials",
		Args: func(cmd *cobra.Command, args []string) error {
			// Defends command argv: flags after the separator belong only to the child.
			if len(args) < 2 || cmd.ArgsLenAtDash() != 1 {
				return errors.New("usage: distributed-vault exec <profile> -- <command> [args...]")
			}
			return nil
		}, RunE: func(cmd *cobra.Command, args []string) error {
			client, err := nodeClient()
			if err != nil {
				return err
			}
			code, err := vaultexec.Run(cmd.Context(), client, args[0], vaultexec.Options{
				Args: args[1:], Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(), Signals: signals,
			})
			if err != nil {
				return fmt.Errorf("exec profile: %w", err)
			}
			if code != 0 {
				return &commandExit{code}
			}
			return nil
		},
	}
	root.AddCommand(list, execute, generationCommand())
	return root
}

func generationCommand() *cobra.Command {
	return &cobra.Command{
		Use: "generate-terraform", Short: "Write configured Terraform IAM resources", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			git := exec.CommandContext(cmd.Context(), "git", "rev-parse", "--show-toplevel")
			rootBytes, err := git.Output()
			if err != nil {
				return errors.New("discover repository root: run generate-terraform inside a Git working tree")
			}
			root := strings.TrimSuffix(string(rootBytes), "\n")
			client, err := nodeClient()
			if err != nil {
				return err
			}
			files, err := client.Terraform(cmd.Context())
			if err != nil {
				return fmt.Errorf("generate Terraform: %w", err)
			}
			paths, generateErr := writeTerraformFiles(root, files)
			for _, path := range paths {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), path); err != nil {
					return errors.Join(generateErr, err)
				}
			}
			if generateErr != nil {
				return fmt.Errorf("generate Terraform: %w", generateErr)
			}
			return nil
		},
	}
}
