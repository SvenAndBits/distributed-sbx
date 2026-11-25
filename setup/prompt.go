package setup

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// A secret never reaches an argument.
//
// Everything on a machine can read another process's argv, and the hub's
// password is the one secret that opens the whole fleet: it logs in, and a
// logged-in caller can issue an enrollment token, reach every node's API and
// spawn a process on any of them. A shell history file is the same problem with
// a longer memory.
//
// So it is typed at a terminal with the echo off, or read from a pipe when there
// is no terminal — which is what makes this scriptable without putting the
// secret anywhere it can be read back.
//
// The enrollment token is deliberately not held to this rule: the Nodes screen
// prints it inside a command line, and `enroll` takes it as `--enroll-token`. It
// is a different kind of secret — one use, one hour, and worth exactly one node
// to whoever reads it off a process table — where the password is worth the
// fleet, for as long as nobody changes it. Making the token awkward to paste
// would cost the thing it is for and buy very little.

// AskSecret reads a secret from whoever is running the command.
//
// prompt is written to stderr rather than stdout, so a command whose output is
// being captured still asks its question where a person can see it, and the
// capture holds only the answer.
func AskSecret(in io.Reader, stderr io.Writer, prompt string) (string, error) {
	file, isFile := in.(*os.File)
	if isFile && term.IsTerminal(int(file.Fd())) {
		if _, err := fmt.Fprint(stderr, prompt); err != nil {
			return "", fmt.Errorf("write the prompt: %w", err)
		}

		typed, err := term.ReadPassword(int(file.Fd()))
		// The newline the operator typed was swallowed with the echo, so the
		// next thing printed would otherwise land on the prompt's line.
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read the secret: %w", err)
		}

		return strings.TrimSpace(string(typed)), nil
	}

	// Not a terminal: one line off the pipe. Bounded, because whatever is on the
	// other end is not necessarily a script that meant to send a password.
	reader := bufio.NewReader(io.LimitReader(in, maxSecret))
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the secret: %w", err)
	}

	return strings.TrimSpace(line), nil
}

// maxSecret is how much of a pipe is read looking for one. A password is a line;
// anything longer is something that was piped here by mistake.
const maxSecret = 4 << 10
