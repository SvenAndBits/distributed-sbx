package node_test

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// lifecycleTimeline is every lifecycle report a topic's operations tell the
// hub, in the order they were told.
type lifecycleTimeline struct {
	mu      sync.Mutex
	reports []protocol.LifecycleProgressReport
	// terminals receives each operation's last report.
	terminals chan protocol.LifecycleProgressReport
}

func newLifecycleTimeline() *lifecycleTimeline {
	return &lifecycleTimeline{terminals: make(chan protocol.LifecycleProgressReport, 8)}
}

func (s *lifecycleTimeline) announce(report protocol.LifecycleProgressReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reports = append(s.reports, report)
	if report.Status == protocol.OperationSucceeded || report.Status == protocol.OperationFailed {
		s.terminals <- report
	}
}

func prepareCommand(t *testing.T, topic, checkout string) protocol.LifecycleCommand {
	t.Helper()
	return protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_prepare", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}
}

func restartCommand(t *testing.T, topic, checkout string) protocol.LifecycleCommand {
	t.Helper()
	return protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_restart", Kind: protocol.OperationRestart,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "abc",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}
}

// readyLifecycleNode is a prepared topic with lifecycle custody and operation
// output wired after its preparation: the restart that follows is the one
// under test.
func readyLifecycleNode(t *testing.T, topic string, fake *recordingSandbox) (*node.Node, *lifecycleTimeline, *sandbox.PreparedStore, string) {
	t.Helper()

	timeline := newLifecycleTimeline()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	marks := preparedMarks(t, n)
	checkout, _ := gitSandboxCheckout(t, "# valid config\n")
	prepareSandboxLifecycle(t, n, topic, checkout)
	awaitCall(t, fake.prepared)
	drainPreparation(t, fake)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, timeline.announce)
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})
	return n, timeline, marks, checkout
}
