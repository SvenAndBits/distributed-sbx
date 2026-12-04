package main

import (
	"os"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The sampler writes, and its sweeper deletes, only under the data root's
// instrumentation directory: never the runtime home, which holds preserved
// data such as the managed volume store.
func TestSandboxInstrumentationStaysInItsDirectory(t *testing.T) {
	t.Parallel()

	root := setup.DataRoot(t.TempDir())
	recorder, sweeper, err := sandboxInstrumentation(root)
	if err != nil {
		t.Fatal(err)
	}
	if recorder.Root() != root.Instrumentation() {
		t.Fatalf("recorder root = %q, want %q", recorder.Root(), root.Instrumentation())
	}
	if sweeper.Root != root.Instrumentation() || sweeper.Root == root.Runtime() {
		t.Fatalf("sweeper root = %q, want %q and not the runtime home %q", sweeper.Root, root.Instrumentation(), root.Runtime())
	}
	if info, err := os.Stat(root.Instrumentation()); err != nil || !info.IsDir() {
		t.Fatalf("the instrumentation directory was not created: %v", err)
	}
}
