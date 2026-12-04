package main

import (
	"context"
	"fmt"
	"io"
	"runtime"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Installing a node is one command, and it is the same command the hub has.
//
// There is no reason for two daemons in one product to be installed two
// different ways, so `distributed-node setup` and `distributed-hubd setup` do
// the same four things: check what they were given, write it into the
// environment file the unit reads, check that what is now in that file is
// enough to run on, and enable the unit and start it.
//
// It is deliberately not `enroll`. Setting a machine up and introducing it to a
// hub are two questions with two answers, and a machine can be installed long
// before anybody has a token for it — that is what an unclaimed node is.

// runSetupNode is what `setup` does, with the machine named so it can be
// exercised against a temporary directory and a recorded systemctl.
func runSetupNode(
	ctx context.Context, service setup.Scope,
	settings map[string]string, host setup.Host, stdout io.Writer,
) error {
	_, err := setupNode(ctx, service, settings, host, sandboxCapable(), stdout)
	return err
}

type setupNodeResult struct {
	Service       setup.Scope `json:"service"`
	Configuration string      `json:"configuration"`
	Started       bool        `json:"started"`
	Command       string      `json:"command"`
	HubConfigured bool        `json:"hubConfigured"`
}

// capable is whether this node boots VMs (sandboxCapable), named so a test can
// ask for either answer on any build.
func setupNode(
	ctx context.Context, service setup.Scope,
	settings map[string]string, host setup.Host, capable bool, stdout io.Writer,
) (setupNodeResult, error) {
	scope, err := setup.Write(ctx, host, setup.Node, service, settings, stdout)
	if err != nil {
		return setupNodeResult{}, fmt.Errorf("write this machine's configuration: %w", err)
	}

	path, err := host.EnvPath(setup.Node, scope)
	if err != nil {
		return setupNodeResult{}, fmt.Errorf("find the configuration: %w", err)
	}
	configured, err := setup.ReadEnv(path)
	if err != nil {
		return setupNodeResult{}, fmt.Errorf("read %s back: %w", path, err)
	}

	// What the file says rather than what this command was given, which is what
	// keeps a second run safe: `setup --addr` on a machine that was already told
	// where its projects go is not an operator taking that setting away.
	//
	// Reading it back is also why the refusal comes after the write rather than
	// before it: what was given has to be merged with what was already there
	// before there is anything to judge. So a refused run has still written the
	// settings it was given, which is the same thing a second run would do — the
	// unit is what it leaves alone, and the unit is what would otherwise fail to
	// start behind a command that had already reported success.
	if err := requireProjectDir(configured["DISTRIBUTED_PROJECT_DIR"]); err != nil {
		return setupNodeResult{}, err
	}
	// Unset is the default under the daemon's home; a set one must be what the
	// daemon starts with: there, and — on a node that boots VMs, as serve
	// decides — short enough for the runtime's sockets on this machine.
	if dir := configured[setup.DataDirEnv]; dir != "" {
		root, err := setup.ResolveDataRoot(dir, "")
		if err != nil {
			return setupNodeResult{}, fmt.Errorf("node data directory: %w", err)
		}
		if err := root.CheckSocketPaths(runtime.GOOS); err != nil {
			if capable {
				return setupNodeResult{}, fmt.Errorf("node data directory: %w", err)
			}
			// This build or machine boots no VMs, and serve starts with it.
			if err := announce(stdout, "warning: %s; a sandbox-capable node would not start with it\n", err); err != nil {
				return setupNodeResult{}, err
			}
		}
	}

	controlled, err := setup.ControlResult(ctx, host, setup.Node, scope, setup.Enable, stdout)
	if err != nil {
		return setupNodeResult{}, fmt.Errorf("start the daemon: %w", err)
	}
	result := setupNodeResult{
		Service:       scope,
		Configuration: path,
		Started:       controlled.Applied,
		Command:       controlled.Command,
		HubConfigured: configured["DISTRIBUTED_HUB"] != "",
	}

	// The one thing setup cannot do for a machine: a node with no hub is a node
	// nobody has claimed. It serves its own API and waits, which is a legitimate
	// way to install one, and saying so beats letting an operator wonder why it
	// is not in the fleet.
	if configured["DISTRIBUTED_HUB"] == "" {
		if err := announce(stdout,
			"no hub configured, so this node is unclaimed and waiting. "+
				"Claim it with `distributed-node enroll`.\n"); err != nil {
			return setupNodeResult{}, err
		}
	}

	return result, nil
}
