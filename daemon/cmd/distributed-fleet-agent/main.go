package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/fleetagent"
)

func main() {
	os.Exit(run())
}

func run() int {
	directory := flag.String("runtime-dir", "", "Protected Fleet directory")
	flag.Parse()
	if *directory == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "distributed-fleet-agent: --runtime-dir is required")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := fleetagent.RunGuest(ctx, *directory, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "distributed-fleet-agent: service failed")
		return 1
	}
	return 0
}
