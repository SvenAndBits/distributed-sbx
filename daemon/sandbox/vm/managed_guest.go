//go:build sandboxvm

package vm

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// managedOutputLimit bounds what a guest script may return: the guest's output
// is untrusted and a runaway command must not be carried into an observation.
const managedOutputLimit = 32 << 10

func managedGuestScript(ctx context.Context, sb *microsandbox.Sandbox, script string) (string, error) {
	out, err := sb.Exec(ctx, "/bin/sh", []string{"-c", script}, microsandbox.WithExecUser("0"))
	if err != nil {
		return "", fmt.Errorf("managed guest service: %w", err)
	}
	text := out.Stdout() + out.Stderr()
	if len(text) > managedOutputLimit {
		text = text[len(text)-managedOutputLimit:]
	}
	if out.ExitCode() != 0 {
		return text, fmt.Errorf("managed guest service exited %d: %s", out.ExitCode(), text)
	}
	return text, nil
}

// managedReadiness proves the image contract and the engine, and answers with
// the base version the contract script read out of the guest.
func managedReadiness(ctx context.Context, sb *microsandbox.Sandbox, enabled bool) (string, error) {
	contract, err := managedGuestScript(ctx, sb, ManagedDockerContractScript())
	if err != nil {
		return "", fmt.Errorf("unsupported managed sandbox image: %w", err)
	}
	if _, err := managedGuestScript(ctx, sb, ManagedDockerReadinessScript(enabled)); err != nil {
		return "", fmt.Errorf("docker readiness: %w", err)
	}
	return ManagedSandboxGuestBaseVersion(contract), nil
}

func guestDiskUsage(ctx context.Context, sb *microsandbox.Sandbox, mount string) (int64, error) {
	text, err := managedGuestScript(ctx, sb, "df -B1 --output=used -- "+shellQuote(mount))
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(text)
	// The guest's df output is untrusted and an absent measurement is not zero.
	if len(fields) != 2 || fields[0] != "Used" {
		return 0, fmt.Errorf("unexpected df output for %s: %q", mount, text)
	}
	used, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || used < 0 {
		return 0, fmt.Errorf("invalid df usage for %s: %q", mount, fields[1])
	}
	return used, nil
}
