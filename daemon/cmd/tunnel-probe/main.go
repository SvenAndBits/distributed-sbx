// Command tunnel-probe puts any local TCP service behind a hub's tunnel.
//
// It is the node daemon's hub link with the daemon taken out: it enrolls
// exactly as a node does, and terminates every stream the hub opens against
// whatever address it was given. That makes it the way to ask "does this
// survive the tunnel?" about something the daemon does not speak — the
// prototype uses it to put a stock `python -m http.server` behind the hub's
// local port, so that a failure there is the tunnel's fault and nothing else's.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stderr)
	stop()

	if err != nil {
		fmt.Fprintf(os.Stderr, "tunnel-probe: %v\n", err) //nolint:errcheck // nothing to do if stderr is gone
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stderr io.Writer) error {
	var hub, target, token, credentials, name, apiToken string

	cmd := &cobra.Command{
		Use:   "tunnel-probe --hub URL --target ADDR [flags]",
		Short: "Put a local TCP service behind a hub's tunnel",
		Args:  cobra.NoArgs,

		// The error goes back to main, which prints it behind the binary's name.
		SilenceUsage:  true,
		SilenceErrors: true,
		// The context this was called with, rather than cmd.Context(): there is
		// one command here and it is built where the context already is, so
		// taking it back out of cobra would be a longer way to the same value.
		RunE: func(_ *cobra.Command, _ []string) error {
			return probe(ctx, hub, target, token, credentials, name, apiToken)
		},
	}

	f := cmd.Flags()
	f.StringVar(&hub, "hub", "", "hub enrollment endpoint, e.g. ws://127.0.0.1:29300/enroll")
	f.StringVar(&target, "target", "", "local address every stream is dialled against")
	f.StringVar(&token, "token", "", "enrollment token, used until the hub issues a credential")
	f.StringVar(&credentials, "credentials", "tunnel-probe.json",
		"where to keep the issued credential")
	f.StringVar(&name, "name", "tunnel-probe", "how this node calls itself to the hub")
	f.StringVar(&apiToken, "api-token", "", "bearer token the hub presents to the target, as a node announces its API token")

	// Both are the whole point of the command, so cobra refuses without them
	// rather than the probe enrolling nowhere and dialling nothing.
	for _, required := range []string{"hub", "target"} {
		if err := cmd.MarkFlagRequired(required); err != nil {
			return fmt.Errorf("declare --%s required: %w", required, err)
		}
	}

	// Never nil: cobra reads os.Args when its arguments are nil, so a caller
	// meaning "no arguments" would hand it this process's own command line.
	if args == nil {
		args = []string{}
	}
	cmd.SetArgs(args)
	cmd.SetOut(stderr)
	cmd.SetErr(stderr)

	//nolint:wrapcheck // either a RunE error, already described, or cobra's own sentence
	return cmd.ExecuteContext(ctx)
}

// probe enrolls as a node would and terminates every stream the hub opens.
func probe(ctx context.Context, hub, target, token, credentials, name, apiToken string) error {
	link := &hublink.Link{
		Hub:            hub,
		Target:         target,
		Token:          token,
		CredentialPath: credentials,
		Describe: protocol.EnrollRequest{
			InstanceID: "ins_tunnel_probe",
			Name:       name,
			Platform:   runtime.GOOS + "/" + runtime.GOARCH,
			Version:    "probe",
			Token:      apiToken,
		},
	}

	if err := link.Run(ctx); err != nil {
		return fmt.Errorf("hub link: %w", err)
	}

	return nil
}
