//go:build sandboxvm

package smoke

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// stepTopicTerminal opens, attaches to and closes a terminal on the reconciled
// topic through the node that reconciled it: the operator's way into the VM.
func stepTopicTerminal(t *testing.T, s *smoke) {
	if s.restarted == nil {
		t.Fatal("no reconciled node: the reconcile step did not run")
	}
	proveTopicTerminal(t, s.ctx, s.restarted, smokeTopic)
}

// shOnly is a shell list with every entry off but the POSIX floor, so the
// smoke's commands read the same in every guest image.
func shOnly() protocol.ShellList {
	list := protocol.DefaultShellList()
	for i := range list.Entries {
		list.Entries[i].Enabled = list.Entries[i].Kind == protocol.ShellSh
	}
	return list
}

// proveTopicTerminal opens a terminal on the topic, attaches to it, and proves
// the shell runs in the Linux guest with the topic's Vault and MCP bearers;
// then closes it.
func proveTopicTerminal(t *testing.T, ctx context.Context, n *node.Node, topic string) {
	t.Helper()
	opened, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shOnly()})
	if err != nil {
		t.Fatalf("open a terminal on %s: %v", topic, err)
	}
	if opened.TopicID != topic || opened.Launch.Shell.Executable == "" {
		t.Fatalf("terminal result = %+v", opened)
	}
	if listed := n.TopicTerminals(topic); len(listed) != 1 || listed[0].ID != opened.ID {
		t.Fatalf("topic terminals = %+v, want the one opened", listed)
	}
	live, err := n.LiveTerminal(opened.ID)
	if err != nil {
		t.Fatal(err)
	}
	awaitTerminalOutput(t, ctx, live,
		`printf '__terminal__%s|%s|%s\n' "$(uname -s)" "${DISTRIBUTED_VAULT_TOKEN:+vault}" "${DISTRIBUTED_MCP_TOKEN:+mcp}"`,
		"__terminal__Linux|vault|mcp")
	if err := n.CloseTerminal(opened.ID, true); err != nil {
		t.Fatalf("close the terminal: %v", err)
	}
	if _, err := n.LiveTerminal(opened.ID); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("terminal after close = %v, want ErrNotFound", err)
	}
}

// awaitTerminalOutput types a command into an attached shell and waits for a
// marker in what it prints.
//
// A failure says what was typed, every output event with its arrival time
// after the write, and the terminal's screen as the node renders it then, so
// a stall can be told apart from output that arrived in a shape the match
// missed.
func awaitTerminalOutput(t *testing.T, ctx context.Context, live *pty.Process, command, want string) {
	t.Helper()
	view := live.Attach()
	defer view.Detach()
	seen := view.Snapshot().Data
	events := []string{fmt.Sprintf("attach snapshot %q", seen)}
	typed := time.Now()
	if _, err := live.Write([]byte(command + "\n")); err != nil {
		t.Fatal(err)
	}
	report := func() string {
		screen := live.Attach()
		defer screen.Detach()
		return fmt.Sprintf("typed %q\nevents:\n  %s\nscreen after %v: %q",
			command+"\n", strings.Join(events, "\n  "), time.Since(typed).Round(time.Millisecond), screen.Snapshot().Data)
	}
	deadline := time.NewTimer(terminalWait)
	defer deadline.Stop()
	for !strings.Contains(seen, want) {
		select {
		case event, ok := <-view.Output():
			if !ok {
				t.Fatalf("terminal ended before %q: %v\n%s", want, view.Err(), report())
			}
			events = append(events, fmt.Sprintf("+%v %q", time.Since(typed).Round(time.Microsecond), event.Data))
			seen += string(event.Data)
		case <-deadline.C:
			t.Fatalf("terminal did not print %q:\n%s", want, report())
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
