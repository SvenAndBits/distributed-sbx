package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
	"github.com/spf13/cobra"
)

func newRelayProxyCommand(out io.Writer) *cobra.Command {
	var stateDir string
	var hostsFile string
	var readyFD int
	command := noJSONCommand(&cobra.Command{
		Use: "relay-proxy <start|serve|stop|status>", Hidden: true, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := vm.RunRelayProxy(cmd.Context(), args[0], stateDir, hostsFile, readyFD, out); err != nil {
				return fmt.Errorf("guest relay proxy: %w", err)
			}
			return nil
		},
	})
	command.Flags().StringVar(&stateDir, "state-dir", vm.RelayProxyStateDir, "guest proxy runtime directory")
	command.Flags().StringVar(&hostsFile, "hosts-file", "/etc/hosts", "guest hosts file")
	command.Flags().IntVar(&readyFD, "ready-fd", 0, "supervisor readiness descriptor")
	return command
}

// hideNodeGuestListeners removes the node's own guest listeners from the
// topic's port list: the relay's proxy and the node-managed sshd.
func hideNodeGuestListeners(snapshot *stats.Snapshot) {
	owned := make(map[int]bool)
	commands := make(map[int]string)
	for _, process := range snapshot.Processes {
		commands[process.PID] = process.Command
		args := strings.Fields(process.Command)
		// Only the layer's internal proxy is hidden; an application that took
		// the public port remains visible when arming reports a conflict.
		if len(args) >= 3 && args[0] == vm.LayerBinary && args[1] == "relay-proxy" && args[2] == "serve" {
			owned[process.PID] = true
		}
	}
	snapshot.Ports = slices.DeleteFunc(snapshot.Ports, func(port stats.Port) bool {
		return owned[port.PID] || vm.GuestSSHDListener(port.Port, commands[port.PID])
	})
}
