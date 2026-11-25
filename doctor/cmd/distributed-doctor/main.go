// Command distributed-doctor diagnoses a distributed-sbx installation on one
// machine.
//
// It is a third binary rather than a verb on either daemon because of what it
// is about. A node can say whether it is running and a hub can say what it last
// heard; neither can say that the unit an operator configured is not the unit
// that is running, or that the package was upgraded while the daemon carried on
// with the binary it had already opened. Those are facts about the relationship
// between several separately installed things, and they are visible only from
// beside all of them — including from beside the ones that are not there, which
// is most of them on most machines.
//
// It also has to keep working when the thing it is diagnosing does not, which a
// verb on a broken daemon cannot.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// version is overridden at build time via -ldflags, as both daemons' are.
var version = "dev"

func main() {
	if err := becomeOperator(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "distributed-doctor:", err) //nolint:errcheck // nothing to do if stderr is gone
		os.Exit(exitTrouble)
	}

	// The signals a command an operator is watching should answer: the context
	// reaches every program this runs, so a wedged systemctl or a hung binary
	// is interrupted with the doctor rather than outliving it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code, err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()

	if err != nil {
		fmt.Fprintln(os.Stderr, "distributed-doctor:", err) //nolint:errcheck // nothing to do if stderr is gone
	}

	os.Exit(code)
}

// exit codes. A diagnostic tool's exit status is read by whatever runs it in a
// cron job or a provisioning script, so the three statuses a report can reach
// are three codes rather than "did the program work".
const (
	exitPass    = 0
	exitWarn    = 1
	exitFail    = 2
	exitTrouble = 3
)
