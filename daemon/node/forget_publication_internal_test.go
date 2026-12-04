package node

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestForgetFencesTerminalPublication(t *testing.T) {
	env := []string{"PATH=" + os.Getenv("PATH")}
	n, err := New(Config{ID: "nod_forget_fence", Env: env, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	live, err := pty.Start(pty.Spec{Argv: []string{"bash", "--noprofile", "--norc", "-c", "exec cat"}, Env: env, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.terminals["trm_fence"] = &terminal{Terminal: protocol.Terminal{ID: "trm_fence", TopicID: "tpc_fence"}, live: live}
	n.mu.Unlock()
	// Hold the terminal's End inside its first process-table read.
	ending, release := gatePS(t).hold(t)
	done := make(chan error, 1)
	go func() { done <- n.forgetTopic("tpc_fence") }()
	select {
	case <-ending:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("forget did not reach captured process termination")
	}
	// The terminal still exists while End is blocked, exactly the publication
	// window that previously let a late shell escape the doomed snapshot.
	n.mu.Lock()
	_, exists := n.terminals["trm_fence"]
	n.mu.Unlock()
	if !exists {
		release()
		t.Fatal("forget retired the terminal before End completed")
	}
	created, openErr := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_fence", Shells: protocol.ShellList{Entries: []protocol.ShellEntry{{Kind: protocol.ShellSh, Enabled: true}}}})
	if openErr == nil {
		// Bound cleanup even when running this regression against the defect.
		late, err := n.LiveTerminal(created.ID)
		if err == nil {
			t.Cleanup(func() { _ = late.End() })
		}
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forget did not finish after release")
	}
	if !errors.Is(openErr, ErrInvalid) || !strings.Contains(openErr.Error(), "being forgotten") {
		t.Fatalf("terminal published after forget snapshot: %+v %v", created, openErr)
	}
}
