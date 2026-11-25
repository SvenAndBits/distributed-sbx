package stats

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
)

// lsofOutput accepts status 1 for unmatched selectors, including a pid that
// exited during a query. Partial output still describes the surviving pids.
// The command is passed in so the execution policy can be tested with real
// process exits on Linux as well as macOS; native query tests use real lsof.
func lsofOutput(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	out, err := cmd.Output()
	// Cancellation must not turn a killed query into a successful empty report.
	if cause := ctx.Err(); cause != nil {
		return nil, fmt.Errorf("lsof: %w", cause)
	}
	if err != nil {
		var exit *exec.ExitError
		// Only a completed, undiagnosed no-match exit is an inventory result.
		// Signals, other statuses and diagnostics indicate a failed query.
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
			return out, nil
		}
		return nil, fmt.Errorf("lsof: %w", err)
	}
	return out, nil
}
