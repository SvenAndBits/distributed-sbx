package node

import (
	"testing"
	"time"
)

func TestShutdownStopBudgetFitsTheServiceManager(t *testing.T) {
	// launchd kills a job 20 seconds after SIGTERM by default; the stops, the
	// 5-second hub report wait and the API server's 5-second shutdown grace
	// (distributed-node's shutdownGrace) must finish inside it on macOS.
	const launchdDefaultExitTimeout = 20 * time.Second
	const hubReportWait = 5 * time.Second
	const serverShutdownGrace = 5 * time.Second
	if got := shutdownStopBudget("darwin"); got != 8*time.Second || got+hubReportWait+serverShutdownGrace >= launchdDefaultExitTimeout {
		t.Fatalf("darwin stop budget = %s, want 8s", got)
	}
	if got := shutdownStopBudget("linux"); got != 60*time.Second {
		t.Fatalf("linux stop budget = %s, want 60s", got)
	}
}
