package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/doctor"
	"github.com/SvenAndBits/distributed-sbx/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/setup"
)

// The command tree this binary answers.
//
// `check` is "what is here, and is any of it wrong", `fix` repairs what it can
// of that, `update` moves the machine to a release, and `install` puts
// distributed-sbx on it in the first place. The hidden verbs are
// the privileged children those run through sudo.
//
// Flags are `--flag`, as in both daemons: pflag reads a single dash as a
// cluster of shorthands, so no long form takes one and no shorthands are
// declared.
func newRoot(m doctor.Machine, stdout io.Writer, stdin io.Reader, stderr io.Writer) *cobra.Command {
	var asJSON, verbose bool

	root := &cobra.Command{
		Use:   "distributed-doctor",
		Short: "Diagnose a distributed-sbx installation on this machine",
		Long: "Install, diagnose, repair and update the distributed-sbx components on this machine: the node, the hub," +
			" the desktop app and this program.",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	// The bare string, as both daemons print it, rather than cobra's
	// "distributed-doctor version dev".
	root.SetVersionTemplate("{{.Version}}\n")

	root.PersistentFlags().BoolVar(&asJSON, "json", false,
		"write the report as JSON instead of for a person")
	root.PersistentFlags().BoolVar(&verbose, "verbose", false,
		"write every check, with what it expected and what it saw")

	root.AddCommand(
		newCheckCommand(m, stdout, stdin, stderr, &asJSON, &verbose),
		newCheckSystemCommand(m, stdout, stdin, stderr),
		newFixCommand(m, stdout, stdin, stderr, &asJSON, &verbose),
		newUpdateCommand(m, stdout, stdin, stderr, &asJSON, &verbose),
		newInstallCommand(m, stdout, stdin, &verbose),
		newBackupCommand(stdout),
		newRestoreConfigurationCommand(),
		newWaitSystemCommand(m),
	)

	return root
}

func newCheckCommand(m doctor.Machine, stdout io.Writer, stdin io.Reader, stderr io.Writer, asJSON, verbose *bool) *cobra.Command {
	var hubURL string

	command := &cobra.Command{
		Use:   "check",
		Short: "Say what is installed here and what is wrong with it",
		Long: "Show what is installed, then each problem with how to fix it.\n\n" +
			"Exits 0 when nothing is wrong, 1 on a warning, 2 on a problem, and 3 when the command itself failed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			hub, err := hubFor(hubURL, stdin, stderr)
			if err != nil {
				return err
			}

			report, err := doctor.CheckWithHub(cmd.Context(), m, hub)
			if err != nil {
				return fmt.Errorf("check this machine: %w", err)
			}

			if err := write(stdout, *asJSON, report, *verbose); err != nil {
				return err
			}

			// The report's own conclusion is this command's exit status, and
			// cobra must not turn it into an error message: nothing went wrong
			// with the program, and "distributed-doctor: exit 2" printed under
			// a clean report would read as one.
			return exitCode(report.Worst())
		},
	}

	command.Flags().StringVar(&hubURL, "hub", "",
		"also compare this machine with what a hub last heard; the operator's password is asked for")

	return command
}

// newCheckSystemCommand is the privileged child of check: the components that
// run as their own system user, checked as root, as a JSON report on stdout.
// The --hub password arrives on stdin, never in the arguments.
func newCheckSystemCommand(m doctor.Machine, stdout io.Writer, stdin io.Reader, stderr io.Writer) *cobra.Command {
	var hubURL string

	command := &cobra.Command{
		Use:    "check-system",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			hub, err := hubFor(hubURL, stdin, stderr)
			if err != nil {
				return err
			}

			system, err := systemMachine(m)
			if err != nil {
				return err
			}

			report, err := doctor.CheckSystem(cmd.Context(), system, hub)
			if err != nil {
				return fmt.Errorf("check this machine's system services: %w", err)
			}

			return writeJSON(stdout, report)
		},
	}

	command.Flags().StringVar(&hubURL, "hub", "", "also compare the system node with what this hub last heard")

	return command
}

// systemMachine is the machine as the privileged child sees it: root, with the
// home of the operator who asked, so the user-scope files it reads beside the
// system ones are theirs and not root's.
func systemMachine(m doctor.Machine) (doctor.Machine, error) {
	name := os.Getenv("SUDO_USER")
	if name == "" || name == "root" {
		return m, nil
	}

	operator, err := user.Lookup(name)
	if err != nil {
		return doctor.Machine{}, fmt.Errorf("find %s, who asked for this: %w", name, err)
	}
	m.Host.Home = operator.HomeDir

	return m, nil
}

// hubFor turns the --hub flag into the tier's configuration, asking for the
// password when one is wanted.
//
// The password is never a flag. Everything on a machine can read another
// process's argv, and this one opens the whole fleet — it logs in, and a
// logged-in caller can issue an enrolment token and reach every node. So it is
// typed at a terminal with the echo off, or read from a pipe where there is no
// terminal, which is `setup.AskSecret`'s whole subject.
func hubFor(hubURL string, stdin io.Reader, stderr io.Writer) (doctor.Hub, error) {
	if hubURL == "" {
		return doctor.Hub{}, nil
	}

	password, err := setup.AskSecret(stdin, stderr, "the hub's operator password: ")
	if err != nil {
		return doctor.Hub{}, fmt.Errorf("read the hub's password: %w", err)
	}
	if password == "" {
		// Refused rather than sent. AskSecret answers "" at EOF, so a run under
		// cron with nothing on stdin would otherwise post an empty password,
		// report the hub as refusing it, and spend an attempt against the hub's
		// own throttle — a wrong diagnosis for "nothing was typed". `enroll`
		// guards this the same way.
		return doctor.Hub{}, errors.New("hub comparison requires a password")
	}

	return doctor.Hub{URL: hubURL, Password: password}, nil
}

func newFixCommand(m doctor.Machine, stdout io.Writer, stdin io.Reader, stderr io.Writer, asJSON, verbose *bool) *cobra.Command {
	var (
		yes    bool
		hubURL string
	)

	command := &cobra.Command{
		Use:   "fix [check...]",
		Short: "Repair what check finds, after saying what it will do",
		Long: "Run the checks, show what the doctor will do about them and what is left to you, and" +
			" ask once whether to go ahead. Then ask what only you know — which of two services" +
			" stays, where checkouts go — carry it out, and run the checks again.\n\n" +
			"With no terminal nothing is done unless --yes, which does everything that asks" +
			" nothing. Naming checks restricts the run to those. Exits like `check` does, on the" +
			" report from afterwards.",
		RunE: func(cmd *cobra.Command, checks []string) error {
			// The password first, before any question a repair asks: both read
			// stdin, and the prompt for a secret has to be the first thing a
			// person is asked, on a line of its own.
			hub, err := hubFor(hubURL, stdin, stderr)
			if err != nil {
				return err
			}

			before, err := doctor.CheckWithHub(cmd.Context(), m, hub)
			if err != nil {
				return fmt.Errorf("check this machine: %w", err)
			}
			plan := doctor.PlanFix(before, checks)

			// The plan goes to the person before the question does, on stderr
			// with the question when the answer is JSON, so the JSON stays a
			// document.
			human := stdout
			if *asJSON {
				human = stderr
			}
			options := answerers(yes, ask.Terminal(stdin), stdin, stderr)
			if err := doctor.RenderFixPlan(human, plan, options.Confirm != nil); err != nil {
				return fmt.Errorf("write the plan: %w", err)
			}

			options.Hub = hub
			// Each step is written as it finishes. A line that cannot be
			// written does not stop the repairs after it; it is this
			// command's failure once they are done.
			var unwritten error
			options.Progress = func(outcome doctor.Outcome) {
				if err := doctor.RenderFixOutcome(human, outcome); err != nil && unwritten == nil {
					unwritten = err
				}
			}

			fixed, err := doctor.Fix(cmd.Context(), m, plan, options)
			if err != nil {
				return fmt.Errorf("fix this machine: %w", err)
			}
			if unwritten != nil {
				return fmt.Errorf("write what was done: %w", unwritten)
			}

			// Both ways out reach the exit status. The JSON branch returned
			// early once, and a run whose afterwards was a warning exited 0 —
			// which a script reading the status would take as "fixed".
			if *asJSON {
				if err := writeJSON(stdout, fixed); err != nil {
					return err
				}
			} else {
				if len(plan.Steps)+len(plan.Left) > 0 {
					if _, err := fmt.Fprintln(stdout); err != nil {
						return fmt.Errorf("write the report: %w", err)
					}
				}
				if err := doctor.RenderCheck(stdout, fixed.After, *verbose); err != nil {
					return fmt.Errorf("write the report: %w", err)
				}
			}

			return exitCode(fixed.After.Worst())
		},
	}

	command.Flags().BoolVar(&yes, "yes", false,
		"go ahead without asking, doing everything that asks nothing")
	command.Flags().StringVar(&hubURL, "hub", "",
		"also compare with what a hub last heard, and repair what that finds; the operator's password is asked for")

	return command
}

// answerers are who agrees to a fix and who answers its questions.
//
// --yes agrees; otherwise a terminal is asked, once, and nobody else is taken
// for a yes. Questions are asked only at a terminal: a run with none leaves the
// repairs that ask undone. One Asker for both, because both read stdin and a
// second reader would lose what the first had buffered.
func answerers(yes, terminal bool, stdin io.Reader, stderr io.Writer) doctor.Options {
	var options doctor.Options
	if yes {
		options.Confirm = func(doctor.FixPlan) bool { return true }
	}
	if !terminal {
		return options
	}

	asker := ask.New(stdin, stderr)
	if !yes {
		options.Confirm = func(doctor.FixPlan) bool {
			// A question that could not be asked or answered is a no.
			agreed, err := asker.Confirm("Go ahead?")

			return err == nil && agreed
		}
	}
	options.Answer = asker.Ask

	return options
}

func newUpdateCommand(m doctor.Machine, stdout io.Writer, stdin io.Reader, stderr io.Writer, asJSON, verbose *bool) *cobra.Command {
	var (
		check      bool
		yes        bool
		handedOver bool
		// withContainers is a handed-over update whose agreed plan named
		// containers. A doctor before container support hands over without
		// it, having shown a plan with none.
		withContainers bool
		release        string
		hubURL         string
	)

	command := &cobra.Command{
		Use:   "update [--check] [--release <tag>] [--hub <url>] [--yes]",
		Short: "Move this machine to a release, or say what that would do",
		Long: "Resolve a release — the latest stable one unless --release names another — and work" +
			" out what each installed component would move to and by what means: a .deb through" +
			" apt, a formula through brew; a container is named with the image to run, and a file nothing owns" +
			" is left to you. The plan says what that costs, and what it leaves alone.\n\n" +
			"With --check that is all. Without it the plan is printed, you are asked once, and" +
			" then it is carried out: every file is downloaded and verified against the release's" +
			" SHA256SUMS before any is installed, the hub's database is backed up before the hub" +
			" moves, and the checks run again afterwards. The doctor moves" +
			" first and the new one carries out the rest.\n\n" +
			"It asks for root through sudo where apt and the system unit need it. With no terminal" +
			" nothing is changed unless --yes. Exits like `check` does on the report from afterwards," +
			" and 2 when a step failed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The password first, before the question the update asks: both
			// read stdin, and the prompt for a secret has to be the first
			// thing a person is asked, on a line of its own.
			hub, err := hubFor(hubURL, stdin, stderr)
			if err != nil {
				return err
			}

			installations, err := doctor.Discover(cmd.Context(), m)
			if err != nil {
				return fmt.Errorf("look at this machine: %w", err)
			}

			target, err := doctor.ResolveRelease(cmd.Context(), m, release)
			if err != nil {
				return fmt.Errorf("resolve the release: %w", err)
			}

			plan := doctor.PlanUpdateWithHub(cmd.Context(), m, installations, target, hub)
			var leftContainers []string
			if handedOver && !withContainers {
				for _, step := range plan.Steps {
					if step.Owner == doctor.Docker && step.Changes {
						leftContainers = append(leftContainers, step.Container)
					}
				}
				plan = doctor.WithoutContainerChanges(plan)
			}

			if check {
				if *asJSON {
					return writeJSON(stdout, plan)
				}

				return doctor.RenderPlan(stdout, plan, false)
			}

			// The plan goes to the person before the question does, on stderr
			// with the question when the answer is JSON, so the JSON stays a
			// document.
			human := stdout
			if *asJSON {
				human = stderr
			}
			confirm := planConfirmer(yes, ask.Terminal(stdin), stdin, stderr)
			// A doctor handed over to carries on the list the old one began,
			// below the plan the operator already read and agreed to.
			if !handedOver {
				if err := doctor.RenderPlan(human, plan, confirm != nil); err != nil {
					return fmt.Errorf("write the plan: %w", err)
				}
			}

			// Each thing done is written as it finishes, below a blank line
			// under the plan. A line that cannot be written does not stop the
			// update; it is this command's failure once the update is done.
			started := handedOver
			var unwritten error
			progress := func(done doctor.Done) {
				if !started {
					started = true
					if _, err := fmt.Fprintln(human); err != nil && unwritten == nil {
						unwritten = err
					}
				}
				if err := doctor.RenderUpdateProgress(human, done); err != nil && unwritten == nil {
					unwritten = err
				}
			}

			updated, err := doctor.Update(cmd.Context(), m, installations, plan, doctor.UpdateOptions{
				Confirm:  confirm,
				Progress: progress,
				Hub:      hub,
			})
			if err != nil {
				return fmt.Errorf("update this machine: %w", err)
			}
			if unwritten != nil {
				return fmt.Errorf("write what was done: %w", unwritten)
			}

			// Render before asking; JSON stdout is emitted once with the final
			// post-repair report rather than an obsolete pre-repair observation.
			if err := doctor.RenderUpdated(human, updated, *verbose); err != nil {
				return fmt.Errorf("write the report: %w", err)
			}

			// Update-plan approval does not consent to this intentional repair.
			// Offer it separately after the fresh post-update report; shared-tool
			// checks can independently request macOS authorization.
			if ask.Terminal(stdin) && updated.Handoff == "" && !updated.Failed() {
				plan := doctor.PlanFix(updated.After, []string{doctor.ClaudeKeychainCheck})
				if len(plan.Steps) > 0 {
					// The repair's own Ask is the consent gate, even when --yes
					// agreed to the preceding update plan.
					options := answerers(true, true, stdin, stderr)
					options.Hub = hub
					if err := doctor.RenderFixPlan(human, plan, true); err != nil {
						return fmt.Errorf("write authorization plan: %w", err)
					}
					fixed, err := doctor.Fix(cmd.Context(), m, plan, options)
					if err != nil {
						return fmt.Errorf("repair node Keychain access: %w", err)
					}
					updated.After = fixed.After
					if err := doctor.RenderCheck(human, fixed.After, *verbose); err != nil {
						return fmt.Errorf("write authorization report: %w", err)
					}
				}
			}
			if *asJSON {
				if err := writeJSON(stdout, updated); err != nil {
					return err
				}
			}

			// The doctor before this one showed a plan without them, so they
			// wait for an update the operator agrees to with them in it.
			if len(leftContainers) > 0 {
				if _, err := fmt.Fprintf(human, "\nRun distributed-doctor update again to recreate %s from the new image.\n",
					strings.Join(leftContainers, ", ")); err != nil {
					return fmt.Errorf("write what is left: %w", err)
				}
			}

			if updated.Handoff != "" {
				// The new doctor takes this process over, with the release
				// pinned so it finishes the plan the operator agreed to, and
				// the agreement carried as --yes: the question was asked once.
				// --hub is not carried; the password is not this process's to
				// hand on, and the fleet was named before the question.
				args := []string{updated.Handoff, "update", "--release", plan.Release, "--yes", "--handed-over"}
				if doctor.ChangesContainers(plan) {
					args = append(args, "--with-containers")
				}
				if *asJSON {
					args = append(args, "--json")
				}

				return handOff(args)
			}

			if updated.Failed() {
				return statusError{exitFail}
			}

			return exitCode(updated.After.Worst())
		},
	}

	command.Flags().BoolVar(&check, "check", false, "plan the update and change nothing")
	// Set by the doctor that hands over, never by a person.
	command.Flags().BoolVar(&handedOver, "handed-over", false, "carry on an update another doctor began")
	command.Flags().Lookup("handed-over").Hidden = true
	command.Flags().BoolVar(&withContainers, "with-containers", false, "the update handed over agreed to move containers")
	command.Flags().Lookup("with-containers").Hidden = true
	command.Flags().BoolVar(&yes, "yes", false, "carry the plan out without asking")
	command.Flags().StringVar(&release, "release", "", "the release to move to; the latest stable one unless set")
	command.Flags().StringVar(&hubURL, "hub", "",
		"also name the hub's other nodes, which this leaves alone; the operator's password is asked for")

	return command
}

// planConfirmer is who agrees to the whole update, once, after the plan has
// been printed. The same rule as fix's: --yes agrees, a terminal is asked, and
// nobody else is taken for a yes.
func planConfirmer(yes, terminal bool, stdin io.Reader, stderr io.Writer) func(doctor.Plan) bool {
	if yes {
		return func(doctor.Plan) bool { return true }
	}
	if !terminal {
		return nil
	}

	asker := ask.New(stdin, stderr)

	return func(doctor.Plan) bool {
		// A question that could not be asked or answered is a no.
		agreed, err := asker.Confirm("Update?")

		return err == nil && agreed
	}
}

// writeJSON writes any document as the report would be written.
func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("write as JSON: %w", err)
	}

	return nil
}

// gitHubEnv names a server to ask about releases and download them from in
// place of github.com, laid out as doctor.Machine.GitHub describes. The suites
// in web/e2e-vm run the packaged doctor against a release they serve on
// loopback and set it; unset, which is every operator's machine, is GitHub.
const gitHubEnv = "DISTRIBUTED_DOCTOR_GITHUB_URL"

// machine is the real machine. The zero value of every seam in it but the
// GitHub server, which is what a command that is actually running on the
// machine wants; the tests build their own.
func machine() doctor.Machine {
	return doctor.Machine{GitHub: strings.TrimSuffix(os.Getenv(gitHubEnv), "/")}
}

// write renders a report, as JSON or for a person.
func write(w io.Writer, asJSON bool, report doctor.Report, verbose bool) error {
	if asJSON {
		return writeJSON(w, report)
	}

	if err := doctor.RenderCheck(w, report, verbose); err != nil {
		return fmt.Errorf("write the report: %w", err)
	}

	return nil
}

// statusError carries a report's conclusion out to main as an exit code,
// without being a message anybody prints.
type statusError struct{ code int }

func (e statusError) Error() string { return fmt.Sprintf("exit %d", e.code) }

func exitCode(status doctor.Status) error {
	switch status {
	case doctor.Fail:
		return statusError{exitFail}
	case doctor.Warn:
		return statusError{exitWarn}
	default:
		return nil
	}
}

// run is the whole command, so a test can exercise it without a process.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	return runWith(ctx, machine(), args, stdout, stderr, os.Stdin)
}

// runWith is run with the machine and the standard input named, so a test can
// keep the privileged child from running and exercise the password prompt
// without a terminal.
func runWith(ctx context.Context, m doctor.Machine, args []string, stdout, stderr io.Writer, stdin io.Reader) (int, error) {
	// The tree is built without a context and given one here: ExecuteContext is
	// what puts it on the command every RunE reads with cmd.Context(). The
	// linter cannot see through that indirection.
	//nolint:contextcheck // see above
	root := newRoot(m, stdout, stdin, stderr)

	// Never nil. Cobra reads os.Args when its arguments are nil, so a caller
	// meaning "no arguments" would hand this process's own command line to the
	// tree — in a test, the go runner's -test.timeout and friends.
	if args == nil {
		args = []string{}
	}
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return exitPass, nil
	}

	var status statusError
	if ok := asStatus(err, &status); ok {
		return status.code, nil
	}

	// Returned as it is, not wrapped. What comes back is either the error a
	// RunE already described or cobra's own sentence about a flag, and main
	// prints it behind "distributed-doctor: " — a wrapper here would only add a
	// second prefix to a finished sentence.
	//nolint:wrapcheck // see above
	return exitTrouble, err
}

// asStatus is errors.As for the one error type that is not a failure.
func asStatus(err error, target *statusError) bool {
	status, ok := err.(statusError) //nolint:errorlint // the only producer wraps nothing
	if ok {
		*target = status
	}

	return ok
}
