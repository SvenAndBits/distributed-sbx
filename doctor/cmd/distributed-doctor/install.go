package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/doctor/wizard"
)

// The install wizard's front end: the wizard's steps and the review drawn as
// one form, then the install itself. What is asked, in which order and what an
// answer must be are the wizard's, and how a question looks is ask's; nothing
// here decides any of it.

func newInstallCommand(m doctor.Machine, stdout io.Writer, stdin io.Reader, verbose *bool) *cobra.Command {
	var release string

	command := &cobra.Command{
		Use:   "install [--release <tag>]",
		Short: "Install distributed-sbx on this machine, asking what it should run",
		Long: "Choose which components to install: the hub, a node, or the desktop app. Review and confirm" +
			" the configuration, then install the components and check the machine.\n\n" +
			"Installs this doctor's release unless --release selects another. Rerunning the command" +
			" reconfigures components that are already installed.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !ask.Terminal(stdin) {
				return errors.New("install needs a terminal")
			}

			installations, err := doctor.Discover(cmd.Context(), m)
			if err != nil {
				return fmt.Errorf("look at this machine: %w", err)
			}
			w, target, err := doctor.InstallMachine(cmd.Context(), m, installations, release, version)
			if err != nil {
				return fmt.Errorf("resolve the release: %w", err)
			}

			answers := wizard.New(w)
			if err := askInstall(stdout, stdin, w, answers, target.Version); err != nil {
				return err
			}

			if _, err := fmt.Fprintln(stdout); err != nil {
				return fmt.Errorf("write the progress: %w", err)
			}
			var unwritten error
			installed, err := doctor.RunInstall(cmd.Context(), m, target, w, answers, doctor.InstallOptions{
				Progress: func(done doctor.Done) {
					if err := doctor.RenderUpdateProgress(stdout, done); err != nil && unwritten == nil {
						unwritten = err
					}
				},
			})
			if err != nil {
				return fmt.Errorf("install: %w", err)
			}
			if unwritten != nil {
				return fmt.Errorf("write what was done: %w", unwritten)
			}

			if err := doctor.RenderInstalled(stdout, installed, wizard.Next(w, answers), *verbose); err != nil {
				return fmt.Errorf("write the report: %w", err)
			}
			if installed.Failed() {
				return statusError{exitFail}
			}

			return exitCode(installed.After.Worst())
		},
	}

	command.Flags().StringVar(&release, "release", "", "the release to install; this doctor's own unless set")

	return command
}

// askInstall asks the wizard's questions and shows the review, as one form:
// Esc goes back a step from any of them, the review included. It answers nil
// once the operator says install, and refuses to while the review is blocked.
func askInstall(stdout io.Writer, stdin io.Reader, w wizard.Machine, a *wizard.Answers, version string) error {
	heading := "Install distributed-sbx"
	if version != "" {
		heading += " " + version
	}
	if _, err := fmt.Fprintf(stdout, "── %s ──\n\n", heading); err != nil {
		return fmt.Errorf("write the heading: %w", err)
	}

	install := &choice{blocked: func() string { return wizard.Blocked(w, a) }}
	if err := ask.Run(installForm(w, a, version, install), stdin, stdout); err != nil {
		if errors.Is(err, ask.ErrStopped) {
			return errNothingInstalled
		}

		return err //nolint:wrapcheck // ask's own sentence
	}
	if !install.Get() {
		return errNothingInstalled
	}

	return nil
}

var errNothingInstalled = errors.New("stopped; nothing was installed")

// installForm is the questions and the review, as one form.
//
// Every answer is written through an accessor that holds mu, and the review
// reads the answers holding it too: huh draws the review in a goroutine of its
// own, while the fields are written on its main one as keys arrive.
func installForm(w wizard.Machine, a *wizard.Answers, version string, install *choice) *huh.Form {
	var mu sync.Mutex

	return huh.NewForm(append(questions(w, a, &mu), review(w, a, &mu, version, install))...)
}

// questions is every step as a group, each shown while the answers so far
// lead to it.
func questions(w wizard.Machine, a *wizard.Answers, mu *sync.Mutex) []*huh.Group {
	steps := []wizard.Step{
		wizard.What, wizard.Pieces, wizard.Reach, wizard.URLs, wizard.Pass, wizard.Relay,
		wizard.RelayHost, wizard.Scope, wizard.Dir, wizard.Enroll, wizard.Linger,
	}

	// The project directory moves with the scope, and the relay with who
	// reaches the hub, and a field reads its value only when it is given one
	// — so the answer they move with hands them the new one.
	var (
		dir   *huh.Input
		relay *huh.Select[string]
	)

	groups := make([]*huh.Group, 0, len(steps)+1)
	for _, step := range steps {
		var fields []huh.Field
		for _, f := range a.Fields(w, step) {
			answer := huh.Accessor[string](setter{mu: mu, get: f.Answer, set: func(value string) { *f.Answer = value }})
			switch step {
			case wizard.Reach:
				answer = setter{mu: mu, get: &a.Reach, set: a.SetReach, then: func() {
					// Nil while the form is built, as the directory is below.
					if relay != nil {
						relay.Accessor(setter{mu: mu, get: &a.Relay, set: func(value string) { a.Relay = value }})
					}
				}}
			case wizard.Scope:
				answer = setter{mu: mu, get: &a.Scope, set: func(scope string) { a.SetScope(scope, w) }, then: func() {
					// Nil while the form is built: the select sets its first
					// answer before the directory's input exists, and that
					// input is then built with the answer already moved.
					if dir != nil {
						dir.Accessor(setter{mu: mu, get: &a.ProjectDir, set: func(value string) { a.ProjectDir = value }})
					}
				}}
			case wizard.What, wizard.Pieces, wizard.URLs, wizard.Pass, wizard.Relay,
				wizard.RelayHost, wizard.Dir, wizard.Enroll, wizard.Linger:
			}

			var field huh.Field
			if f.Answers != nil {
				field = ask.Many(f.Question, many{mu: mu, answers: f.Answers}, wizard.CheckPieces)
			} else {
				field = ask.Field(f.Question, answer)
			}
			if input, ok := field.(*huh.Input); ok && step == wizard.Dir {
				dir = input
			}
			if choice, ok := field.(*huh.Select[string]); ok && step == wizard.Relay {
				relay = choice
			}
			fields = append(fields, field)
		}

		groups = append(groups, huh.NewGroup(fields...).WithHideFunc(func() bool {
			return !slices.Contains(wizard.Steps(w, a), step)
		}))
	}

	return groups
}

// review is the last group: what the install will do, and whether to.
func review(w wizard.Machine, a *wizard.Answers, mu *sync.Mutex, version string, install *choice) *huh.Group {
	// Tall enough for the longest review, so the form is sized for it
	// before its rows are known: huh sizes every step to the tallest when it
	// starts, and would cut the top off a review that grew past that.
	note := huh.NewNote().Title("This will:").Height(reviewHeight).DescriptionFunc(func() string {
		mu.Lock()
		rows, blocked := wizard.Review(w, a, version), wizard.Blocked(w, a)
		mu.Unlock()

		var out strings.Builder
		if err := doctor.RenderReview(&out, rows, blocked); err != nil {
			return err.Error()
		}

		return literal(out.String())
	}, a)

	confirm := huh.NewConfirm().Affirmative("Install").Negative("Quit").Accessor(install).
		Validate(func(yes bool) error {
			if why := wizard.Blocked(w, a); yes && why != "" {
				return errors.New(why)
			}

			return nil
		})

	return huh.NewGroup(note, confirm)
}

// reviewHeight is the most lines a review takes: its heading, a row for the
// packages and one for the app, three for the hub and three for the node, and
// the reason it is blocked, wrapped once, below a blank line.
const reviewHeight = 13

// literal is text a Note shows as it is: a Note reads *, _, ` and \ as
// markup, and the review's relay row has a *.
func literal(text string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`").Replace(text)
}

// choice is the answer to the review: install or not. Until it is given it is
// install when the review allows it, and not when the review is blocked, so
// Enter on a blocked review quits and Esc still goes back.
type choice struct {
	blocked func() string
	given   *bool
}

func (c *choice) Get() bool {
	if c.given != nil {
		return *c.given
	}

	return c.blocked() == ""
}

func (c *choice) Set(yes bool) { c.given = &yes }

// setter is an answer, read and written holding mu, whose setting may change
// other answers too, and then something that is not an answer.
type setter struct {
	mu   *sync.Mutex
	get  *string
	set  func(string)
	then func()
}

func (s setter) Get() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return *s.get
}

func (s setter) Set(value string) {
	s.mu.Lock()
	s.set(value)
	s.mu.Unlock()

	if s.then != nil {
		s.then()
	}
}

// many is a choice of several, read and written holding mu.
type many struct {
	mu      *sync.Mutex
	answers *[]string
}

func (m many) Get() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(*m.answers)
}

func (m many) Set(answers []string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	*m.answers = answers
}
