package node

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestResetRetiresCheckedTerminalsSynchronously(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "successful termination"
		if fail {
			name = "failed termination retains custody"
		}
		t.Run(name, func(t *testing.T) {
			env := []string{"PATH=" + os.Getenv("PATH")}
			n, err := New(Config{ID: "nod_reset_retirement", Env: env, Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			gate := gatePS(t)
			restore := func() {}
			if fail {
				// Every process-table read fails, so End signals nothing.
				restore = gate.fail(t)
			}
			t.Cleanup(func() {
				restore()
				if err := n.Close(); err != nil {
					t.Error(err)
				}
			})
			live, err := pty.Start(pty.Spec{Argv: []string{"bash", "--noprofile", "--norc", "-c", `while IFS= read -r line; do printf '__root__%s\n' "$line"; done`}, Env: env, Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			assertRootResponsive(t, live)
			term := &terminal{Terminal: protocol.Terminal{ID: "trm_reset", TopicID: "tpc_reset"}, live: live}
			n.mu.Lock()
			n.terminals[term.ID] = term
			n.mu.Unlock()
			// Deliberately do not start n.reap: model that goroutine not being
			// scheduled before reset returns. The real PTY pump and End still run.
			err = n.startTopicReset(protocol.TopicResetCommand{TopicID: "tpc_reset", Project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/widgets"}}, "soft-reset", protocol.PhaseUpdatingCheckout, func(context.Context, *sandboxPrep) {})
			if fail {
				if !errors.Is(err, pty.ErrUnsignalled) {
					t.Fatalf("reset termination failure was hidden: %v", err)
				}
				if got, err := n.LiveTerminal(term.ID); err != nil || got != live {
					t.Fatalf("failed reset lost terminal custody: %v", err)
				}
				assertRootResponsive(t, live)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-live.Exited():
			default:
				t.Fatal("reset returned before checked terminal exit")
			}
			if _, err := n.LiveTerminal(term.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("reset depended on asynchronous terminal retirement: %v", err)
			}
		})
	}
}

func assertRootResponsive(t *testing.T, live *pty.Process) {
	t.Helper()
	attachment := live.Attach()
	defer attachment.Detach()
	// Echoed input lacks this prefix; only the running shell can produce the reply.
	if _, err := live.Write([]byte("unfrozen\n")); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for !strings.Contains(output.String(), "__root__unfrozen") {
		select {
		case event, ok := <-attachment.Output():
			if !ok {
				t.Fatal("root exited after aborted cleanup")
			}
			output.Write(event.Data)
		case <-timer.C:
			t.Fatal("root was left stopped after aborted cleanup")
		}
	}
}
