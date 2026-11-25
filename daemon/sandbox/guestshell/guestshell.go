// Package guestshell defines the exec primitive the node uses for guest-side
// work inside a sandboxed topic's VM that is neither a terminal nor a file.
package guestshell

import "context"

// Shell runs one shell script inside a sandboxed topic's VM and answers
// with what it printed. The real implementation is the sandbox-tagged
// daemon/sandbox/vm.Shell, over the microsandbox SDK; a test stands in for it
// where a hypervisor is out of reach.
type Shell interface {
	// Run executes script in the guest and answers with what it printed and the
	// status it exited with.
	//
	// cwd is an absolute guest directory. env is added to the guest's own login
	// environment rather than replacing it, so the image's PATH survives.
	//
	// The error is the exec failing to run at all; a script that ran and exited
	// non-zero comes back as an exit code with its stderr.
	Run(ctx context.Context, script, cwd string, env map[string]string) (stdout, stderr string, exit int, err error)
}
