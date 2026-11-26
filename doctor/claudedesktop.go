package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The Claude Desktop helper, distributed-claude-desktop (ADR 0061).
//
// Optional and macOS only: it is installed on its own with Homebrew, never by
// `install`, and an absent helper is no finding. When it is there, the doctor
// asks the helper itself about its login and the Include block in
// ~/.ssh/config, and asks brew whether its sync service runs. The version is
// compared with the other components' by the skew check like every other
// component's.

const (
	// claudeDesktopBinary is the helper's command and its formula's name.
	claudeDesktopBinary = "distributed-claude-desktop"

	// claudeDesktopLogin is the login command an operator runs, without the
	// hub's URL.
	claudeDesktopLogin = claudeDesktopBinary + " login --hub"

	// claudeDesktopRenewal is how long before its end an expiring login is
	// reported. A hub session lasts a fixed 30 days.
	claudeDesktopRenewal = 5 * 24 * time.Hour

	claudeDesktopLoginCheck   = "claude-desktop.login"
	claudeDesktopIncludeCheck = "claude-desktop.ssh-include"
	claudeDesktopServiceCheck = "claude-desktop.service"
)

// discoverClaudeDesktop is the helper on a Mac, and absent anywhere else.
func discoverClaudeDesktop(ctx context.Context, m Machine) Installation {
	if m.goos() != "darwin" {
		return Installation{Component: ClaudeDesktop}
	}

	return m.discoverBinary(ctx, ClaudeDesktop, claudeDesktopBinary)
}

// claudeDesktopStatus is what `distributed-claude-desktop status --json`
// prints.
type claudeDesktopStatus struct {
	LoggedIn bool      `json:"loggedIn"`
	Hub      string    `json:"hub"`
	Expires  time.Time `json:"expires"`
	Expired  bool      `json:"expired"`
	Include  bool      `json:"include"`
}

// claudeDesktopChecks are the helper's login, its Include block and its
// service.
func claudeDesktopChecks(ctx context.Context, m Machine, installation Installation, now time.Time) []Result {
	// The login and the Include block are the operator's, under the
	// operator's home; under sudo this doctor runs again as the operator, so
	// root here is a root login with a home of its own.
	if m.root() {
		return []Result{{
			Check: claudeDesktopLoginCheck, Component: ClaudeDesktop, Status: Skip,
			Observed: "Skipped: the helper's login belongs to the operator, and this check runs as root.",
			Expected: "the helper is logged in to a hub",
		}}
	}

	results := claudeDesktopLoginChecks(ctx, m, installation, now)

	if installation.Owner == Homebrew {
		results = append(results, claudeDesktopServiceCheckResult(ctx, m))
	}

	return results
}

// claudeDesktopLoginChecks asks the helper about its login and the Include
// block. `status --json` exits with status 1 when the helper is not logged in
// or the login has expired, and prints the JSON first either way.
func claudeDesktopLoginChecks(ctx context.Context, m Machine, installation Installation, now time.Time) []Result {
	const rule = "the helper is logged in to a hub, and not within 5 days of the login's end"

	said, runErr := m.run(ctx, installation.Path, "status", "--json")
	var status claudeDesktopStatus
	if err := json.NewDecoder(strings.NewReader(said)).Decode(&status); err != nil {
		trouble := strings.TrimSpace(said)
		if runErr != nil {
			trouble = runErr.Error() + ": " + trouble
		}

		return []Result{fail(ClaudeDesktop, claudeDesktopLoginCheck,
			fmt.Sprintf("Could not read the helper's status: %s.", strings.TrimSuffix(trouble, ": ")),
			rule, nil)}
	}

	if !status.LoggedIn && !status.Expired {
		return []Result{warn(ClaudeDesktop, claudeDesktopLoginCheck,
			"The helper is not logged in to a hub, so Claude Desktop lists no topics.",
			rule,
			&Repair{What: "log the helper in: run `" + claudeDesktopLogin + "` with the hub's URL"})}
	}

	relogin := &Repair{What: "log the helper in again", Command: claudeDesktopLogin + " " + status.Hub}
	date := status.Expires.Local().Format("2006-01-02 15:04")
	var login Result
	switch {
	case status.Expired || !now.Before(status.Expires):
		login = warn(ClaudeDesktop, claudeDesktopLoginCheck,
			fmt.Sprintf("The helper's login to %s ended on %s; Claude Desktop cannot connect to topics.", status.Hub, date),
			rule, relogin)
	case status.Expires.Sub(now) < claudeDesktopRenewal:
		login = warn(ClaudeDesktop, claudeDesktopLoginCheck,
			fmt.Sprintf("The helper's login to %s ends on %s.", status.Hub, date),
			rule, relogin)
	default:
		login = pass(ClaudeDesktop, claudeDesktopLoginCheck,
			fmt.Sprintf("The helper is logged in to %s until %s.", status.Hub, date), rule)
	}

	const includeRule = "~/.ssh/config includes the helper's SSH configuration"
	include := pass(ClaudeDesktop, claudeDesktopIncludeCheck,
		"~/.ssh/config includes the helper's SSH configuration.", includeRule)
	if !status.Include {
		include = warn(ClaudeDesktop, claudeDesktopIncludeCheck,
			"~/.ssh/config does not include the helper's SSH configuration, so ssh cannot reach the topics Claude Desktop lists.",
			includeRule,
			&Repair{What: "log in again, which adds the Include block", Command: claudeDesktopLogin + " " + status.Hub})
	}

	return []Result{login, include}
}

// claudeDesktopServiceCheckResult is whether Homebrew's service runs the
// helper's sync.
func claudeDesktopServiceCheckResult(ctx context.Context, m Machine) Result {
	const rule = "Homebrew's service runs distributed-claude-desktop sync"
	start := &Repair{What: "start the sync service", Command: "brew services start " + claudeDesktopBinary}

	running, err := m.brewServiceRunning(ctx, claudeDesktopBinary)
	switch {
	case err != nil:
		return warn(ClaudeDesktop, claudeDesktopServiceCheck,
			fmt.Sprintf("Could not ask Homebrew whether the sync service runs: %s.", err), rule, nil)
	case !running:
		return warn(ClaudeDesktop, claudeDesktopServiceCheck,
			"The sync service is not running, so Claude Desktop's SSH hosts do not follow the hub's topics.",
			rule, start)
	}

	return pass(ClaudeDesktop, claudeDesktopServiceCheck, "The sync service is running.", rule)
}
