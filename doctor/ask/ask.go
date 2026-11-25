// Package ask puts the doctor's questions to a person at a terminal.
//
// A Question is what is wanted, independent of how it is asked: `fix` asks
// which of two services stays or where checkouts go, and `install` asks what
// the machine should run. How they look is decided here and nowhere else — as
// huh fields, one at a time for `fix` and as one form for `install` — so the
// two read alike.
package ask

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/huh/v2"
	"golang.org/x/term"
)

// Kind is what shape of answer a question wants.
type Kind string

const (
	// Choice is one of a fixed list of options; the answer is the option's ID.
	Choice Kind = "choice"

	// Value is a line of text.
	Value Kind = "value"

	// Secret is a line of text that is not echoed: a password.
	Secret Kind = "secret"
)

// Question is one thing the doctor needs a person to say.
type Question struct {
	Kind  Kind
	Title string

	// Options are a Choice's answers, the first being the one Enter picks.
	Options []Option

	// Placeholder is an example of a Value, shown in the empty field.
	Placeholder string

	// Validate refuses an answer the question cannot use, saying why. Nil
	// accepts any non-empty answer.
	Validate func(string) error
}

// Option is one answer to a Choice.
type Option struct {
	ID   string
	Name string
	Desc string
}

// ErrStopped is the person stopping the questions, with Ctrl-C.
var ErrStopped = errors.New("stopped")

// Field is a question as a huh field, its answer kept through the accessor.
func Field(q Question, answer huh.Accessor[string]) huh.Field {
	if q.Kind == Choice {
		return huh.NewSelect[string]().Title(q.Title).Options(options(q.Options)...).Accessor(answer)
	}

	input := huh.NewInput().Title(q.Title).Placeholder(q.Placeholder).Accessor(answer).Validate(accepts(q))
	if q.Kind == Secret {
		input.EchoMode(huh.EchoModePassword)
	}

	return input
}

// Many is a choice of several, the chosen options' IDs kept through the
// accessor.
func Many(q Question, answers huh.Accessor[[]string], validate func([]string) error) huh.Field {
	return huh.NewMultiSelect[string]().Title(q.Title).Options(options(q.Options)...).
		Accessor(answers).Validate(validate)
}

// Pointer is an answer kept in a string.
func Pointer(answer *string) huh.Accessor[string] {
	return huh.NewPointerAccessor(answer)
}

// accepts is why an answer will not do, or nil.
func accepts(q Question) func(string) error {
	return func(answer string) error {
		if answer == "" {
			return errors.New("an answer is needed")
		}
		if q.Validate != nil {
			return q.Validate(answer)
		}

		return nil
	}
}

// options are a question's options, each its name and then what it means.
func options(from []Option) []huh.Option[string] {
	width := 0
	for _, option := range from {
		width = max(width, len(option.Name))
	}

	out := make([]huh.Option[string], 0, len(from))
	for _, option := range from {
		label := strings.TrimRight(fmt.Sprintf("%-*s  %s", width, option.Name, option.Desc), " ")
		out = append(out, huh.NewOption(label, option.ID))
	}

	return out
}

// Run runs a form on the terminal: in is what is typed, out where it is drawn.
func Run(form *huh.Form, in io.Reader, out io.Writer) error {
	err := form.WithInput(in).WithOutput(out).WithKeyMap(keys()).Run()
	if errors.Is(err, huh.ErrUserAborted) {
		return ErrStopped
	}
	if err != nil {
		return fmt.Errorf("ask: %w", err)
	}

	return nil
}

// keys are huh's own, with Esc going back a step as well as Shift-Tab.
func keys() *huh.KeyMap {
	keymap := huh.NewDefaultKeyMap()
	back := key.NewBinding(key.WithKeys("shift+tab", "esc"), key.WithHelp("esc", "back"))
	keymap.Select.Prev = back
	keymap.MultiSelect.Prev = back
	keymap.Input.Prev = back
	keymap.Confirm.Prev = back
	keymap.Note.Prev = back

	return keymap
}

// Asker asks questions one at a time on a terminal.
type Asker struct {
	in  io.Reader
	out io.Writer
}

// New is an Asker reading keys from in and drawing on out.
func New(in io.Reader, out io.Writer) *Asker {
	return &Asker{in: in, out: out}
}

// Confirm asks a yes-or-no question whose answer on Enter is yes.
func (a *Asker) Confirm(prompt string) (bool, error) {
	agreed := true
	form := huh.NewForm(huh.NewGroup(huh.NewConfirm().Title(prompt).Value(&agreed)))
	if err := Run(form, a.in, a.out); err != nil {
		return false, err
	}

	return agreed, nil
}

// Ask asks until the answer is one the question accepts, and answers with it.
func (a *Asker) Ask(q Question) (string, error) {
	var answer string
	if err := Run(huh.NewForm(huh.NewGroup(Field(q, Pointer(&answer)))), a.in, a.out); err != nil {
		return "", err
	}

	return answer, nil
}

// Terminal is whether r is a terminal a person types at.
func Terminal(r io.Reader) bool {
	file, ok := r.(*os.File)

	return ok && term.IsTerminal(int(file.Fd()))
}
