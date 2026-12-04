package main

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The log sweeper works only under the data root's log directory, never the
// runtime home, and counts as in use every sandbox the runtime holds: a topic
// with only a snapshot has no sandbox whose logs are live.
func TestSandboxLogSweeperSweepsTheLogDirectoryAgainstTheRuntimesSandboxes(t *testing.T) {
	t.Parallel()

	root := setup.DataRoot(t.TempDir())
	sweeper := sandboxLogSweeper(func(context.Context) ([]vm.TopicResources, error) {
		return []vm.TopicResources{
			{Topic: "tpc_running", Generation: 2, Sandbox: "distributed-topic-tpc_running-g2"},
			{Topic: "tpc_archived", Generation: 1, Snapshot: "distributed-topic-tpc_archived-g1"},
		}, nil
	}, root)
	if sweeper.Root != root.Logs() || sweeper.Root == root.Runtime() {
		t.Fatalf("sweeper root = %q, want %q and not the runtime home %q", sweeper.Root, root.Logs(), root.Runtime())
	}
	active, err := sweeper.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"distributed-topic-tpc_running-g2": true}; !maps.Equal(active, want) {
		t.Fatalf("active = %v, want %v", active, want)
	}
	if !sweeper.Current("runtime.log") || sweeper.Current("runtime.log.20261018T143005Z.gz") {
		t.Fatal("the sweeper does not use the runtime's live-log rule")
	}

	refused := errors.New("listing sandboxes: the runtime is not answering")
	failing := sandboxLogSweeper(func(context.Context) ([]vm.TopicResources, error) { return nil, refused }, root)
	if _, err := failing.Active(t.Context()); !errors.Is(err, refused) {
		t.Fatalf("active = %v, want the inventory's failure", err)
	}
}
