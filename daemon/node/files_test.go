package node_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// stubGuestFiles is a guest backend a routing test can recognise by identity:
// TopicFiles hands backends out, it never calls them, so the operations only
// need to exist.
type stubGuestFiles struct{}

func (stubGuestFiles) WriteClipboardImage(context.Context, string, []byte) (string, error) {
	panic("not called")
}

func (stubGuestFiles) PinPath(context.Context, string, string) (files.PinnedPath, error) {
	panic("not called")
}

func (stubGuestFiles) ResolvePath(_ context.Context, _, p string) (string, error) {
	return filepath.EvalSymlinks(p)
}

func (stubGuestFiles) StatRange(context.Context, string, string) (files.RangeInfo, error) {
	panic("not called")
}

func (stubGuestFiles) OpenRange(context.Context, string, string, int64, int64) (io.ReadCloser, error) {
	panic("not called")
}

func (stubGuestFiles) Create(context.Context, string, string, bool) error {
	panic("not called")
}

func (stubGuestFiles) List(context.Context, string, string) (protocol.FileList, error) {
	return protocol.FileList{}, nil
}

func (stubGuestFiles) Open(context.Context, string, string) (io.ReadCloser, int64, error) {
	return nil, 0, nil
}

func (stubGuestFiles) Head(context.Context, string, string) (io.ReadCloser, int64, error) {
	return nil, 0, nil
}

func (stubGuestFiles) Token(context.Context, string, string) (string, error) {
	return "", nil
}

func (stubGuestFiles) Write(
	context.Context, string, string, io.Reader, bool, string,
) (string, error) {
	return "", nil
}

func (stubGuestFiles) Delete(context.Context, string, string, bool) error {
	return nil
}

func (stubGuestFiles) Move(context.Context, string, string, string, bool) error {
	return nil
}

// sandboxedFilesNode is a node with one topic prepared in a "ready" fake VM,
// whose manager hands out the given guest backend.
func sandboxedFilesNode(t *testing.T, backend node.GuestFiles) (*node.Node, string) {
	t.Helper()

	fake := newRecordingSandbox()
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	fake.files = backend
	n := nodeWith(t, node.Config{
		Env: []string{"PATH=" + os.Getenv("PATH")},
	})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_guest_files", checkout)

	return n, checkout
}

// A sandboxed topic browses the guest: TopicFiles answers the manager's
// backend, and a root the client took from a guest directory travels
// verbatim.
func TestTopicFilesRoutesASandboxedTopicToTheGuest(t *testing.T) {
	t.Parallel()

	backend := stubGuestFiles{}
	n, _ := sandboxedFilesNode(t, backend)

	got, root, path, err := n.TopicFiles("tpc_guest_files", "/workspace/widgets", "/workspace/widgets/pkg")
	if err != nil {
		t.Fatalf("TopicFiles: %v", err)
	}
	if got != node.GuestFiles(backend) {
		t.Errorf("TopicFiles backend = %v, want the manager's", got)
	}
	if root != "/workspace/widgets" || path != "/workspace/widgets/pkg" {
		t.Errorf("TopicFiles rewrote a guest root to (%q, %q); guest paths travel verbatim", root, path)
	}
}

// A root that is the topic's host checkout means nothing in the VM. It is
// re-aimed at the clone's own directory, relative to the guest home: the same
// derivation OpenTerminal uses.
func TestTopicFilesReaimsTheHostCheckoutAtTheGuestClone(t *testing.T) {
	t.Parallel()

	n, checkout := sandboxedFilesNode(t, stubGuestFiles{})

	_, root, path, err := n.TopicFiles("tpc_guest_files", checkout, filepath.Join(checkout, "notes", "a.txt"))
	if err != nil {
		t.Fatalf("TopicFiles: %v", err)
	}
	base := filepath.Base(checkout)
	if root != base {
		t.Errorf("root = %q, want the clone directory %q", root, base)
	}
	if want := filepath.Join(base, "notes", "a.txt"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
}

// A sandboxed topic this node holds no preparation record for at all — its VM
// reaped, or the node reinstalled under the same id — is refused exactly as a
// topic whose VM is down. The hub's row says the workspace is a guest's, and
// the host's copy of the shared checkout is not it.
func TestTopicFilesRefusesASandboxedTopicWithNoRecord(t *testing.T) {
	t.Parallel()

	n := nodeWith(t, node.Config{})

	if _, _, _, err := n.TopicFiles("tpc_lost", "/srv/work", "/srv/work"); !errors.Is(err, node.ErrInvalid) {
		t.Errorf("TopicFiles = %v, want ErrInvalid: no record, no host fall-through", err)
	}
}

// A sandboxed topic whose VM is not ready gets no files at all — loudly, and
// never the host's. The same rule its terminals live under.
func TestTopicFilesRefusesASandboxedTopicWhoseVMIsNotReady(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.prepareErr = errors.New("the base image would not pull")
	fake.files = stubGuestFiles{}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	acceptSandboxPreparation(t, n, "tpc_files_not_ready", checkout)
	waitFor(t, "the preparation to fail", func() bool {
		p, ok := n.TopicPreparation("tpc_files_not_ready")
		return ok && p.Status == "failed"
	})

	if _, _, _, err := n.TopicFiles("tpc_files_not_ready", checkout, checkout); !errors.Is(err, node.ErrInvalid) {
		t.Errorf("TopicFiles = %v, want ErrInvalid: no VM, no files", err)
	}
}

// An absolute root a sandboxed topic's browser names goes into the guest as
// it is, even when a directory of that name exists on the host too. The file
// browser's goto names any absolute path, and /etc is on both machines: a
// rehoming keyed on "it exists here" would have pointed the guest at a path
// nothing there answers to.
func TestTopicFilesLeavesAHostPathOutsideTheCheckoutAlone(t *testing.T) {
	t.Parallel()

	n, _ := sandboxedFilesNode(t, stubGuestFiles{})

	_, root, path, err := n.TopicFiles("tpc_guest_files", "/etc", "/etc/hosts")
	if err != nil {
		t.Fatalf("TopicFiles: %v", err)
	}
	if root != "/etc" || path != "/etc/hosts" {
		t.Errorf("TopicFiles re-aimed (%q, %q); only the recorded checkout is rehomed", root, path)
	}
}

// A preparation restored from the manager's inventory records no checkout —
// the node was reinstalled or restarted under a VM it did not prepare — and
// with nothing to rehome against, every path travels verbatim.
func TestTopicFilesRehomesNothingWithoutARecordedCheckout(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	fake.files = stubGuestFiles{}
	fake.reconcileTopics = []string{"tpc_restored"}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	if err := n.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	// A host directory that really is there, so the answer cannot come from
	// the path failing to exist.
	host := t.TempDir()
	_, root, path, err := n.TopicFiles("tpc_restored", host, filepath.Join(host, "a.txt"))
	if err != nil {
		t.Fatalf("TopicFiles: %v", err)
	}
	if root != host || path != filepath.Join(host, "a.txt") {
		t.Errorf("TopicFiles re-aimed (%q, %q) with no checkout recorded", root, path)
	}
}

// A move's destination is re-aimed with the same rule as its path, so the
// guest is never handed one guest path and one host path.
func TestTopicFilesMoveReaimsTheDestination(t *testing.T) {
	t.Parallel()

	n, checkout := sandboxedFilesNode(t, stubGuestFiles{})
	base := filepath.Base(checkout)

	_, root, path, to, err := n.TopicFilesMove("tpc_guest_files",
		checkout, filepath.Join(checkout, "a.txt"), filepath.Join(checkout, "docs", "a.txt"))
	if err != nil {
		t.Fatalf("TopicFilesMove: %v", err)
	}
	if root != base {
		t.Errorf("root = %q, want the clone directory %q", root, base)
	}
	if want := filepath.Join(base, "a.txt"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	if want := filepath.Join(base, "docs", "a.txt"); to != want {
		t.Errorf("to = %q, want %q", to, want)
	}
}

// A topic with no record is refused before either path is looked at.
func TestTopicFilesMoveRefusesATopicWithNoRecord(t *testing.T) {
	t.Parallel()

	n := nodeWith(t, node.Config{})

	if _, _, _, _, err := n.TopicFilesMove("tpc_lost",
		"/srv/work", "/srv/work/a.txt", "/srv/work/b.txt"); !errors.Is(err, node.ErrInvalid) {
		t.Errorf("TopicFilesMove = %v, want ErrInvalid: no record, no host fall-through", err)
	}
}
