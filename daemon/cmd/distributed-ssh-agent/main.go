//go:build linux || darwin

// distributed-ssh-agent is the guest's keyless Unix-agent/core.tcp bridge.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
)

func main() {
	dir := flag.String("runtime-dir", "", "protected runtime directory owned by the image user")
	flag.Parse()
	if *dir == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "distributed-ssh-agent: --runtime-dir is required")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	err := sshagent.Run(ctx, *dir, os.Stdout)
	stop()
	if err != nil {
		// Fixed diagnostics cannot expose client payloads or grow with peer input.
		fmt.Fprintln(os.Stderr, "distributed-ssh-agent: bridge closed")
		os.Exit(1)
	}
}
