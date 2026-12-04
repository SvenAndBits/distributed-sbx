package setup_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// A secret never reaches an argument, so it arrives on stdin. The terminal path
// cannot be exercised without one — there is no pty here, and putting one in
// would be testing golang.org/x/term rather than this — so what is proved is the
// pipe: the shape a script uses, and the one every test of the commands above it
// goes through.

func TestASecretIsReadFromAPipe(t *testing.T) {
	var prompt bytes.Buffer

	got, err := setup.AskSecret(strings.NewReader("hunter2\n"), &prompt, "the password: ")
	if err != nil {
		t.Fatalf("AskSecret: %v", err)
	}
	if got != "hunter2" {
		t.Errorf("secret = %q, want hunter2", got)
	}

	// Nothing was written: a prompt is for a person, and there is nobody on the
	// other end of a pipe to read one.
	if prompt.Len() != 0 {
		t.Errorf("prompted %q, want nothing", prompt.String())
	}
}

func TestASecretWithNoNewlineIsStillRead(t *testing.T) {
	got, err := setup.AskSecret(strings.NewReader("hunter2"), &bytes.Buffer{}, "")
	if err != nil {
		t.Fatalf("AskSecret: %v", err)
	}
	if got != "hunter2" {
		t.Errorf("secret = %q, want hunter2", got)
	}
}

// Only the first line. Whatever else is on the pipe belongs to whatever comes
// next, and a password with a second line in it is a password that was never
// typed.
func TestOnlyTheFirstLineIsTaken(t *testing.T) {
	got, err := setup.AskSecret(strings.NewReader("hunter2\nand more\n"), &bytes.Buffer{}, "")
	if err != nil {
		t.Fatalf("AskSecret: %v", err)
	}
	if got != "hunter2" {
		t.Errorf("secret = %q, want hunter2", got)
	}
}

func TestAnEmptyPipeIsAnEmptySecret(t *testing.T) {
	got, err := setup.AskSecret(strings.NewReader(""), &bytes.Buffer{}, "")
	if err != nil {
		t.Fatalf("AskSecret: %v", err)
	}
	if got != "" {
		t.Errorf("secret = %q, want nothing", got)
	}
}
