package node

import (
	"errors"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// A topic being cleaned up: `claimCleanupTerminals` takes the preparation
// entry out before the topic's terminals have been ended. A terminal opened in
// that window has no environment left to run in, and the answer is the same
// refusal a stopped VM gets — never a login shell on the host.
//
// An internal test because the window is a state between two unexported steps
// of one cleanup, and only the package can stand in it.
func TestATerminalIsRefusedWhileCleanupIsEndingTheTopic(t *testing.T) {
	// The argv seam answers here, as a running VM's does. Without it the guest
	// branch stops before the readiness check this test is about, and the test
	// would pass on a node that never reached it.
	guest := &scriptedGuest{answer: `{"TOOLKIT":"/opt/guest-toolkit"}`, wrapsArgv: true}
	n := sandboxedNode(t, "nod_term_cleanup", sandboxedCheckout(t), guest)

	n.claimCleanupTerminals("tpc_guest")

	_, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_guest"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("OpenTerminal mid-cleanup = %v, want ErrInvalid: no environment, no terminal", err)
	}

	// And nothing was published: a refusal that had already started a shell
	// would have left one on the machine that nothing can name or stop.
	n.mu.Lock()
	opened := len(n.terminals)
	n.mu.Unlock()
	if opened != 0 {
		t.Errorf("a refused open left %d terminal(s) behind", opened)
	}
}
