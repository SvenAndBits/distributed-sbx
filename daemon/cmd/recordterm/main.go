// Command recordterm captures the raw bytes a program writes to a terminal.
//
// The recordings become fixtures for the golden test that diffs the daemon's VT
// emulator against xterm.js. Recording through the daemon's own pty package
// is deliberate: the fixture is then exactly what the daemon would have seen,
// not an approximation produced by some other PTY wrapper.
//
//	cd daemon && go run ./cmd/recordterm --out ../testdata/terminal/htop.raw --settle 3s -- htop
//
// Recordings are made by hand and committed. Nothing in CI runs this.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "recordterm: %v\n", err) //nolint:errcheck // nothing to do if stderr is gone
		os.Exit(1)
	}
}

// run holds the whole command so it can be exercised without a subprocess:
// everything it touches arrives as an argument, which is how the daemons in
// this tree are built too.
func run(args []string, stdout, stderr io.Writer) error {
	var (
		out        string
		cols, rows uint
		send       string
		settle     time.Duration
		limit      time.Duration
	)

	cmd := &cobra.Command{
		Use:   "recordterm --out file.raw [flags] -- command [args...]",
		Short: "Capture the raw bytes a program writes to a terminal",

		// The program to record, and its own arguments, which pflag stops
		// reading at the `--` that introduces them.
		Args:          cobra.MinimumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, program []string) error {
			// The `--` has to have been typed. Without it pflag reads the
			// recorded program's own flags as ours — `recordterm --out f.raw
			// true --settle 300ms` silently sets our settle rather than
			// handing it over, which stdlib flag never did because it stopped
			// at the first non-flag word.
			if cmd.ArgsLenAtDash() != 0 {
				return errors.New("put `--` before the command to record, " +
					"so its own flags are not read as this command's")
			}

			return capture(program, out, uint16(cols), uint16(rows), send, settle, limit, stdout)
		},
	}

	f := cmd.Flags()
	f.StringVar(&out, "out", "", "file to write the recording to")
	f.UintVar(&cols, "cols", 100, "terminal width")
	f.UintVar(&rows, "rows", 30, "terminal height")
	f.StringVar(&send, "send", "", "input to type once the program has settled")
	f.DurationVar(&settle, "settle", 2*time.Second,
		"how long a silence means the program is done drawing")
	f.DurationVar(&limit, "limit", 30*time.Second, "hard cap on the recording length")

	if err := cmd.MarkFlagRequired("out"); err != nil {
		return fmt.Errorf("declare --out required: %w", err)
	}

	// Never nil: cobra reads os.Args when its arguments are nil, so a caller
	// meaning "no arguments" would hand it this process's own command line.
	if args == nil {
		args = []string{}
	}
	cmd.SetArgs(args)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)

	//nolint:wrapcheck // either a RunE error, already described, or cobra's own sentence
	return cmd.Execute()
}

// capture records one program and writes what it drew.
func capture(
	program []string, out string, cols, rows uint16,
	send string, settle, limit time.Duration, stdout io.Writer,
) error {
	// Subscribed before anything reads the PTY, so the recording starts where
	// the program does. A recording that begins wherever the recorder happened
	// to look is missing its opening frames — the mode-sets and the first paint,
	// which are the bytes most likely to catch the emulator out. Both sides of
	// the golden test replay the same file, so a short one does not make them
	// disagree; it quietly tests less.
	sess, att, err := pty.StartAttached(pty.Spec{
		Argv: program,
		Env:  append(os.Environ(), "TERM=xterm-256color"),
		Cols: cols,
		Rows: rows,
	})
	if err != nil {
		return fmt.Errorf("start session: %w", err)
	}
	defer sess.Close() //nolint:errcheck // Close only reports process teardown
	defer att.Detach()

	recorded, err := record(sess, att, send, settle, limit)
	if err != nil {
		return err
	}

	// A fixture with nothing in it is not a recording, and every way of getting
	// one is a mistake: a program that drew nothing, or one that was gone before
	// this started. Saying so beats writing the file and reporting success.
	if len(recorded) == 0 {
		return fmt.Errorf("%s produced no terminal output; no recording was written", program[0])
	}

	if err := os.WriteFile(out, recorded, 0o644); err != nil { //nolint:gosec // a fixture is not a secret
		return fmt.Errorf("write %s: %w", out, err)
	}

	fmt.Fprintf(stdout, "recorded %d bytes to %s\n", len(recorded), out) //nolint:errcheck // best-effort progress

	return nil
}

// record collects output until the program falls silent for settle, sending
// input once after the first silence.
func record(
	sess *pty.Process,
	att *pty.Attachment,
	send string,
	settle, limit time.Duration,
) ([]byte, error) {
	var recorded []byte

	deadline := time.After(limit)
	sent := send == ""

	for {
		select {
		case event, ok := <-att.Output():
			if !ok {
				// Why it ended matters. A recorder dropped for falling behind
				// has a recording that stops mid-stream, and writing that as a
				// fixture is worse than writing none.
				if err := att.Err(); err != nil {
					return nil, fmt.Errorf("recording ended early: %w", err)
				}

				return recorded, nil
			}
			recorded = append(recorded, event.Data...)

		case <-time.After(settle):
			if sent {
				return recorded, nil
			}
			if _, err := sess.Write([]byte(send)); err != nil {
				return nil, fmt.Errorf("send input: %w", err)
			}
			sent = true

		case <-deadline:
			return recorded, nil
		}
	}
}
