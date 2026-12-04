package ask_test

import (
	"errors"
	"strings"
	"testing"

	"charm.land/huh/v2"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
)

// How a question is drawn, without drawing it: the field it becomes, the
// answer it starts on, and what it refuses. Driving huh itself needs a
// terminal, which the VM suite has.

var scopes = ask.Question{
	Kind:  ask.Choice,
	Title: "Which node service should stay?",
	Options: []ask.Option{
		{ID: "user", Name: "user", Desc: "runs as you"},
		{ID: "system", Name: "system", Desc: "runs as its own user"},
	},
}

func TestAChoiceStartsOnItsAnswer(t *testing.T) {
	answer := "system"
	choice, ok := ask.Field(scopes, ask.Pointer(&answer)).(*huh.Select[string])
	if !ok {
		t.Fatal("a choice is not a select")
	}
	if hovered, _ := choice.Hovered(); hovered != "system" {
		t.Errorf("the choice starts on %q", hovered)
	}

	answer = ""
	choice = ask.Field(scopes, ask.Pointer(&answer)).(*huh.Select[string])
	if hovered, _ := choice.Hovered(); hovered != "user" || answer != "user" {
		t.Errorf("with no answer yet the choice starts on %q, answering %q; want the first", hovered, answer)
	}
}

// refusal is what a value's field says about an answer once it is left.
func refusal(t *testing.T, q ask.Question, typed string) error {
	t.Helper()

	input, ok := ask.Field(q, ask.Pointer(&typed)).(*huh.Input)
	if !ok {
		t.Fatalf("a %s is not an input", q.Kind)
	}
	input.Blur()

	return input.Error()
}

func TestAValueIsHeldToTheQuestion(t *testing.T) {
	question := ask.Question{
		Kind: ask.Value, Title: "Where should the node keep checkouts?", Placeholder: "~/projects",
		Validate: func(answer string) error {
			if !strings.HasPrefix(answer, "/") {
				return errors.New("an absolute path, please")
			}

			return nil
		},
	}

	if err := refusal(t, question, ""); err == nil || err.Error() != "an answer is needed" {
		t.Errorf("no answer: %v", err)
	}
	if err := refusal(t, question, "projects"); err == nil || err.Error() != "an absolute path, please" {
		t.Errorf("a relative path: %v", err)
	}
	if err := refusal(t, question, "/srv/projects"); err != nil {
		t.Errorf("an absolute path is refused: %v", err)
	}
	if err := refusal(t, ask.Question{Kind: ask.Secret, Title: "The hub's password"}, "hunter2"); err != nil {
		t.Errorf("a secret with no rule of its own is refused: %v", err)
	}
}

func TestASecretIsNotEchoed(t *testing.T) {
	answer := "hunter2"
	input := ask.Field(ask.Question{Kind: ask.Secret, Title: "The hub's password"}, ask.Pointer(&answer)).(*huh.Input)
	view := input.View()
	if !strings.Contains(view, "The hub's password") {
		t.Fatalf("precondition: the field is not drawn:\n%s", view)
	}
	if strings.Contains(view, "hunter2") {
		t.Errorf("the secret is drawn:\n%s", view)
	}
}
