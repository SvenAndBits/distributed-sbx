package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Reading what belongs to a system daemon.
//
// A system-scope daemon runs as its own user and keeps its configuration, its
// credential and its database where only that user and root can read them. The
// operator's doctor cannot, and root cannot see the operator's user manager or
// home — so neither process alone can check a machine that has both. The
// operator's doctor checks what is the operator's and runs itself as root, once,
// for the rest: the hidden `check-system` verb, which answers with a Report.
//
// What the child found replaces what the parent could see of those components,
// installations and results both. If the child cannot run — no terminal for
// sudo to ask on, a declined prompt — those components are reported as not
// checked rather than guessed at.

// withSystem is the report with the system-scope components checked by this
// program run as root. When sudo will not run it, those components are marked
// as not checked; any other failure of the child is this command's trouble.
// withHub is whether the hub comparison goes with them, because the node's
// credential is one of the things only root can read.
func (m Machine) withSystem(
	ctx context.Context, report Report, system []Component, hub Hub, withHub bool,
) (Report, error) {
	child, err := m.checkSystem(ctx, system, hub, withHub)
	var refused sudoRefused
	switch {
	case errors.As(err, &refused):
		why := refused.Said
		if why == "" {
			why = "sudo did not run it"
		}
		if !m.terminal() {
			why = "there is no terminal to ask: " + why
		}
		for _, component := range system {
			report.Results = append(report.Results, notChecked(component, why))
		}
		if withHub && hub.URL != "" {
			report.Results = append(report.Results, hubNotChecked(why))
		}

		return report, nil
	case err != nil:
		return Report{}, fmt.Errorf("check what runs as its own system user: %w", err)
	}

	// Only what was handed over is taken back. Root cannot see the operator's
	// user manager, so a node whose user unit is on as well reads as a system
	// node to the child; the operator's view of it is the one that sees both.
	for _, component := range system {
		found := find(child.Installations, component)
		if !found.Present {
			// Gone between the two looks, or no longer a system service to
			// the child: either way nothing about it was checked as root.
			report.Results = append(report.Results, notChecked(component, "the privileged check did not find it"))
			if component == Node && withHub && hub.URL != "" {
				report.Results = append(report.Results, hubNotChecked("the privileged check did not find the node"))
			}

			continue
		}
		for i := range report.Installations {
			if report.Installations[i].Component == component {
				report.Installations[i] = found
			}
		}
	}
	for _, found := range child.Results {
		handedOver := containsComponent(system, found.Component) || withHub && strings.HasPrefix(found.Check, "hub.")
		if !handedOver {
			continue
		}
		report.Results = append(report.Results, found)
	}

	return report, nil
}

// checkSystem runs `check-system` as root and reads its report.
//
// The hub's password is handed over on the child's standard input, never in
// its arguments, where anybody on the machine could read it.
func (m Machine) checkSystem(ctx context.Context, system []Component, hub Hub, withHub bool) (Report, error) {
	self, err := os.Executable()
	if err != nil {
		return Report{}, fmt.Errorf("find this program: %w", err)
	}

	args := []string{self, "check-system", "--json"}
	var stdin io.Reader
	if withHub && hub.URL != "" {
		args = append(args, "--hub", hub.URL)
		stdin = strings.NewReader(hub.Password + "\n")
	}

	reason := "read the system node's configuration"
	if containsComponent(system, Hubd) {
		reason = "read the hub's database"
	}

	said, err := m.asRoot(ctx, promptTimeout, reason, stdin, args[0], args[1:]...)
	if err != nil {
		return Report{}, err
	}

	var report Report
	if err := json.Unmarshal([]byte(said), &report); err != nil {
		return Report{}, fmt.Errorf("read what the privileged check said: %w", err)
	}

	return report, nil
}

// notChecked is a component whose checks needed root this run did not have.
func notChecked(component Component, why string) Result {
	what := "Configuration"
	if component == Hubd {
		what = "Database"
	}

	return Result{
		Check:     string(component) + ".privileged",
		Component: component,
		Status:    Skip,
		Observed:  fmt.Sprintf("%s not checked: it needs root and %s.", what, why),
		Expected:  "the checks that need root run",
	}
}

// hubNotChecked is the hub comparison, when it needed the system node's
// credential and root could not be had.
func hubNotChecked(why string) Result {
	return Result{
		Check:     "hub.privileged",
		Component: Node,
		Status:    Skip,
		Observed:  fmt.Sprintf("Hub comparison not checked: it needs root and %s.", why),
		Expected:  "the checks that need root run",
	}
}
