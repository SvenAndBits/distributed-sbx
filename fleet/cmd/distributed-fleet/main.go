package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/spf13/cobra"
)

var version = "dev"

const (
	discoveryTimeout  = 30 * time.Second
	maxDiscoveryBytes = 1 << 20
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	command := newCommand()
	command.SetContext(ctx)
	if err := command.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "distributed-fleet:", err)
		return 1
	}
	return 0
}

func newCommand() *cobra.Command {
	root := &cobra.Command{Use: "distributed-fleet", Version: version, Short: "List this topic's current SSH machines", SilenceUsage: true, SilenceErrors: true}
	var asJSON bool
	list := &cobra.Command{Use: "list", Short: "List current machines and their SSH accounts", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		// Execution-environment validation: project PATH/direnv may select a
		// different client than the node or the image's provisioning probe did.
		output, err := exec.CommandContext(cmd.Context(), "ssh", "-V").CombinedOutput()
		if err != nil {
			return fmt.Errorf("check Fleet OpenSSH client: %w", err)
		}
		if !fleet.ClientSupported(string(output)) {
			return errors.New("fleet requires OpenSSH >=8.9 in this sandbox")
		}
		listing, err := discover(cmd.Context(), os.Getenv("DISTRIBUTED_ENDPOINT"), os.Getenv("DISTRIBUTED_VAULT_TOKEN"))
		if err != nil {
			return err
		}
		if asJSON {
			if err := json.NewEncoder(cmd.OutOrStdout()).Encode(listing); err != nil {
				return fmt.Errorf("write Fleet listing JSON: %w", err)
			}
			return nil
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "CONFIG", listing.ConfigPath); err != nil {
			return fmt.Errorf("write Fleet config path: %w", err)
		}
		out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		if _, err := fmt.Fprintln(out, "MACHINE\tALIASES\tACCOUNT\tSSH TARGET"); err != nil {
			return fmt.Errorf("write Fleet list header: %w", err)
		}
		for _, entry := range listing.Machines {
			if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", entry.Name, strings.Join(entry.Aliases, ", "), entry.Account, entry.Target); err != nil {
				return fmt.Errorf("write Fleet entry: %w", err)
			}
			if entry.Description != "" {
				if _, err := fmt.Fprintf(out, "  %s\n", entry.Description); err != nil {
					return fmt.Errorf("write Fleet description: %w", err)
				}
			}
		}
		if err := out.Flush(); err != nil {
			return fmt.Errorf("flush Fleet listing: %w", err)
		}
		return nil
	}}
	list.Flags().BoolVar(&asJSON, "json", false, "Print configuration path and machines as JSON")
	root.AddCommand(list)
	return root
}

func discover(ctx context.Context, endpoint, token string) (fleet.Listing, error) {
	u, err := url.Parse(endpoint)
	// Caller configuration: only the node-provided authenticated HTTP endpoint.
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || token == "" {
		return fleet.Listing{}, errors.New("run distributed-fleet inside a sandbox topic: DISTRIBUTED_ENDPOINT and DISTRIBUTED_VAULT_TOKEN are required")
	}
	u.Path = "/fleet"
	u.RawQuery = ""
	u.Fragment = ""
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fleet.Listing{}, fmt.Errorf("create Fleet discovery request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return fleet.Listing{}, fmt.Errorf("load Fleet from node: %w", err)
	}
	defer response.Body.Close() //nolint:errcheck // response body is read completely below.
	data, err := io.ReadAll(io.LimitReader(response.Body, maxDiscoveryBytes+1))
	if err != nil {
		return fleet.Listing{}, fmt.Errorf("read Fleet discovery response: %w", err)
	}
	if len(data) > maxDiscoveryBytes {
		return fleet.Listing{}, errors.New("fleet discovery response exceeds bounds")
	}
	if response.StatusCode != http.StatusOK {
		return fleet.Listing{}, fmt.Errorf("fleet discovery failed: HTTP %d", response.StatusCode)
	}
	var listing fleet.Listing
	if err := json.Unmarshal(data, &listing); err != nil {
		return fleet.Listing{}, errors.New("invalid Fleet discovery response")
	}
	if listing.ConfigPath == "" || listing.Machines == nil {
		return fleet.Listing{}, errors.New("incomplete Fleet discovery response")
	}
	return listing, nil
}
