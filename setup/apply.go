package setup

import (
	"context"
	"fmt"
	"io"
	"sort"
)

// The two steps both daemons' `setup` verbs take, and the two `distributed-node
// enroll` takes after it has a credential: write the configuration where the
// unit will read it, and then turn the unit on.
//
// They are separate because the second one costs something. Restarting a node
// ends the harness processes on it — the conversations are resumable and the
// processes are not — so a command has to be able to say that between the two,
// and an operator has to be able to ask for the first without the second.

// Write puts settings into the daemon's environment file and says where they
// went.
//
// The scope is settled here rather than by the caller, so that "which of the two
// units is installed" is answered once and the file written is the file the
// running daemon reads.
func Write(
	ctx context.Context, h Host, d Daemon, asked Scope,
	settings map[string]string, out io.Writer,
) (Scope, error) {
	chosen, err := h.Choose(ctx, d, asked)
	if err != nil {
		return "", err
	}

	if err := Explain(chosen, d, out); err != nil {
		return "", err
	}

	return chosen.Scope, WriteIn(h, d, chosen.Scope, settings, out)
}

// Explain says which daemon is about to be configured, when the machine did not
// settle it.
//
// Only then. On a machine with one unit turned on there is nothing to say and
// saying it would be noise, and a Mac has only the one; where the effective uid
// decided — a fresh package — the operator is one flag away from the other
// answer and should know which one they got. Under sudo it is worth more than
// that: the question could not see their own user units at all.
func Explain(chosen Chosen, d Daemon, out io.Writer) error {
	if chosen.Because != Uid {
		return nil
	}

	if chosen.Blind != "" {
		return say(out,
			"no %s unit is turned on that this can see, so it is configuring the %s one.\n"+
				"  Running under sudo, `systemctl --user` asks root rather than %s — if the\n"+
				"  daemon here is %s's, say so with --service user.\n",
			d.Unit, chosen.Scope, chosen.Blind, chosen.Blind)
	}

	return say(out,
		"no %s unit is turned on yet, so it is configuring the %s one. "+
			"--service picks the other.\n", d.Unit, chosen.Scope)
}

// WriteIn is Write with the scope already settled, for a caller that had to know
// it earlier than this.
//
// `enroll` is that caller: the credential it writes has to land beside the state
// file of the daemon being configured, so it chooses the scope before it opens a
// socket, and choosing again here could not disagree but could certainly cost a
// second pair of systemctl calls.
func WriteIn(h Host, d Daemon, scope Scope, settings map[string]string, out io.Writer) error {
	path, err := h.EnvPath(d, scope)
	if err != nil {
		return err
	}

	if err := MergeEnv(path, settings); err != nil {
		return err
	}

	// Named as they are written. A setting that went to the wrong file is the
	// failure this whole package exists to avoid, and it is invisible unless
	// somebody says which file.
	names := make([]string, 0, len(settings))
	for name := range settings {
		names = append(names, name)
	}
	sort.Strings(names)

	if err := say(out, "wrote %s\n", path); err != nil {
		return err
	}
	for _, name := range names {
		if err := say(out, "  %s=%s\n", name, settings[name]); err != nil {
			return err
		}
	}

	return nil
}

// Control carries an action out on the daemon's unit, or its Homebrew service,
// and says what happened.
//
// A machine with neither installed is ordinary: a daemon run by hand. That is
// not an error — the configuration above is written and correct — so it says
// so and returns.
func Control(
	ctx context.Context, h Host, d Daemon, scope Scope, action Action, out io.Writer,
) error {
	_, err := ControlResult(ctx, h, d, scope, action, out)
	return err
}

// ControlOutcome is what an automated caller needs to know after the human
// explanation has been written.
type ControlOutcome struct {
	Command string
	Applied bool
}

// ControlResult is Control with its machine-readable outcome retained.
func ControlResult(
	ctx context.Context, h Host, d Daemon, scope Scope, action Action, out io.Writer,
) (ControlOutcome, error) {
	line := h.Line(d, scope, action)
	result := ControlOutcome{Command: line}

	if !h.Systemd() {
		installed, err := h.brewHas(ctx, d)
		if err != nil {
			return ControlOutcome{}, err
		}
		if !installed {
			return result, say(out,
				"no Homebrew service for %s is installed, so nothing was started. "+
					"A daemon run by hand takes the configuration above with --%s.\n",
				d.Unit, EnvFileFlag)
		}
	} else {
		installed, err := h.Installed(d)
		if err != nil {
			return ControlOutcome{}, err
		}
		if !has(installed, scope) {
			return result, say(out,
				"no %s unit for %s is installed, so nothing was started. "+
					"A daemon run by hand takes the configuration above on its next start.\n",
				scope, d.Unit)
		}
	}

	if err := h.Do(ctx, d, scope, action); err != nil {
		return ControlOutcome{}, err
	}

	result.Applied = true
	return result, say(out, "%s\n", line)
}

func has(scopes []Scope, want Scope) bool {
	for _, scope := range scopes {
		if scope == want {
			return true
		}
	}

	return false
}

// say writes a line in front of the operator, treating a failed write as fatal:
// a command whose output is going nowhere should not carry on changing a
// machine.
func say(out io.Writer, format string, args ...any) error {
	if _, err := fmt.Fprintf(out, format, args...); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}
