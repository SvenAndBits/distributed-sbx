//go:build !sandboxvm

package main

import (
	"context"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// sandboxCompiled feeds the capability report: this build carries no sandbox
// SDK. That is the reason a node running it gives on a platform sandboxing is
// claimed for. On one that is not — an Intel Mac, where no node ships and this
// is what a build from source gives — the platform is the reason instead,
// because no build would help.
// sandboxcap.Report is where that order lives.
const sandboxCompiled = false

// sandboxCommands adds nothing: the guest PTY wrapper needs the SDK, so it only
// exists in a sandbox-enabled build. See sandbox_on.go.
func sandboxCommands() []*cobra.Command { return nil }

// newSandboxManager builds nothing: this binary was compiled without sandbox
// support, reports no sandbox capability and runs no topic. It exists so
// `CGO_ENABLED=0 go build ./...` and the unit tests build the node free of the
// microsandbox SDK. Sandbox support is a per-platform build behind the
// sandboxvm tag — see sandbox_on.go.
func newSandboxManager(
	func(string, []protocol.DeniedHost, *protocol.DenialSaturation),
	*slog.Logger,
	int,
	setup.DataRoot,
	*cgroup.Tree,
) (node.SandboxManager, *sandbox.Catalog, error) {
	return nil, nil, nil
}

// newSandboxReaper builds nothing either, and this is the only build allowed
// to answer nil: a binary compiled without the SDK never created a sandbox, so
// `distributed-node reset` has none to reap. What it prints says that about the
// build — sandboxcap.UnsupportedBuildReason, the same words
// `sandbox-capability` gives an operator — rather than claiming this machine is
// empty, which is a thing this build cannot see and never had to.
//
// The tagged build cannot use this answer: it can create sandboxes, so a
// runtime it cannot reach is a refusal there instead. See sandbox_on.go.
func newSandboxReaper(context.Context, setup.DataRoot) (sandboxReaper, error) { return nil, nil }
