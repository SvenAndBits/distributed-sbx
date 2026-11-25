//go:build sandboxvm

package vm

import (
	"context"
	"fmt"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// vmRuntime is what the manager's lifecycle asks of the microsandbox runtime:
// sandboxes by name, snapshot groups and their members, and the handles those answer with. The
// node runs on sdkRuntime, the SDK one call for one; the tagged unit tests run
// the same manager over fakeRuntime, which is how the order of these calls on
// the data-safety paths is checked without a hypervisor.
//
// It is the lifecycle's surface and no more. What runs inside a guest — exec,
// the filesystem, the SSH agent, the managed-storage snapshot inspection that
// reads the artifact's files on the host — keeps calling the SDK, through
// Manager.Sandbox or directly.
type vmRuntime interface {
	CreateSandbox(ctx context.Context, name string, opts ...microsandbox.SandboxOption) (attachedSandbox, error)
	GetSandbox(ctx context.Context, name string) (sandboxHandle, error)
	RemoveSandbox(ctx context.Context, name string) error
	// ListSandboxes is every sandbox the runtime holds, all pages walked.
	ListSandboxes(ctx context.Context) ([]sandboxHandle, error)

	// SnapshotCreate publishes a new member of a snapshot group and reports
	// whether the runtime made it the group's head.
	SnapshotCreate(ctx context.Context, opts microsandbox.SnapshotCreateOptions) (snapshotCapture, error)
	// SnapshotOpen opens a snapshot by reference; a bare group name is its head.
	SnapshotOpen(ctx context.Context, ref string) (snapshotArtifact, error)
	SnapshotList(ctx context.Context) ([]snapshotHandle, error)
	// SnapshotHead reads a group's head (`group`) or selects one
	// (`group:member`), and answers with the head's snapshot ID.
	SnapshotHead(ctx context.Context, selector string) (string, error)
	// SnapshotRemove removes one member (`group:member`), including one the
	// newer members descend from. The runtime still refuses to remove a
	// group's head while other members remain.
	SnapshotRemove(ctx context.Context, ref string) error

	ImageDigest(context.Context, string) (string, error)
	RemoveImage(context.Context, string, bool) error
	GoldenGuest(attachedSandbox) (goldenGuest, error)
}

// attachedSandbox is a live connection to a running VM, as the manager holds
// it: what stopping, releasing, the deny reader and a secret rotation need.
// *microsandbox.Sandbox is one.
type attachedSandbox interface {
	Name() string
	Stop(ctx context.Context, opts ...microsandbox.StopOption) error
	Close() error
	Detach(ctx context.Context) error
	LogStream(ctx context.Context, opts microsandbox.LogStreamOptions) (*microsandbox.LogStreamHandle, error)
	Modify(ctx context.Context, opts microsandbox.ModifyOptions) (*microsandbox.SandboxModificationPlan, error)
}

// sandboxHandle is a sandbox the runtime knows by name, running or not.
type sandboxHandle interface {
	Name() string
	Status() microsandbox.SandboxStatus
	ConfigJSON() string
	Stop(ctx context.Context, opts ...microsandbox.StopOption) error
	Kill(ctx context.Context, opts ...microsandbox.KillOption) error
	Modify(ctx context.Context, opts microsandbox.ModifyOptions) (*microsandbox.SandboxModificationPlan, error)
	Connect(ctx context.Context) (attachedSandbox, error)
}

// snapshotHandle is an indexed snapshot: its stable ID and the group it is a
// member of, nil for one outside any group.
type snapshotHandle interface {
	ID() string
	Group() *string
}

// snapshotCapture is what publishing a snapshot answered: the new member's
// stable ID, and whether it became the group's head.
type snapshotCapture struct {
	ID          string
	HeadChanged bool
}

// snapshotArtifact is an opened snapshot: the labels its boot left on it.
type snapshotArtifact interface {
	Labels() map[string]string
}

// sdkSandbox is an attached VM as the SDK's own handle, for everything the
// narrow attachedSandbox does not carry — exec and the guest filesystem. The
// refusal defends those callers from a fake runtime's VM, which has no guest
// to run anything in.
func sdkSandbox(sb attachedSandbox) (*microsandbox.Sandbox, error) {
	vm, ok := sb.(*microsandbox.Sandbox)
	if !ok {
		return nil, fmt.Errorf("the VM %s has no guest to run in: it is not the runtime's", sb.Name())
	}
	return vm, nil
}

// sdkRuntime is the microsandbox SDK, one method per SDK call. The nil checks
// on the way out keep a failed call from answering with a non-nil interface
// around a nil pointer.
type sdkRuntime struct{}

func (sdkRuntime) ImageDigest(ctx context.Context, ref string) (string, error) {
	handle, err := microsandbox.Image.Get(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("read cached image: %w", err)
	}
	return handle.ManifestDigest(), nil
}

func (sdkRuntime) RemoveImage(ctx context.Context, ref string, force bool) error {
	if err := microsandbox.Image.Remove(ctx, ref, force); err != nil {
		return fmt.Errorf("remove cached image: %w", err)
	}
	return nil
}

func (sdkRuntime) GoldenGuest(sb attachedSandbox) (goldenGuest, error) {
	guest, err := sdkSandbox(sb)
	if err != nil {
		return nil, err
	}
	return sdkGoldenGuest{guest}, nil
}

func (sdkRuntime) CreateSandbox(ctx context.Context, name string, opts ...microsandbox.SandboxOption) (attachedSandbox, error) {
	sb, err := microsandbox.CreateSandbox(ctx, name, opts...)
	if err != nil {
		return nil, err
	}
	return sb, nil
}

func (sdkRuntime) GetSandbox(ctx context.Context, name string) (sandboxHandle, error) {
	handle, err := microsandbox.GetSandbox(ctx, name)
	if err != nil {
		return nil, err
	}
	return sdkHandle{handle}, nil
}

func (sdkRuntime) RemoveSandbox(ctx context.Context, name string) error {
	return microsandbox.RemoveSandbox(ctx, name)
}

func (sdkRuntime) ListSandboxes(ctx context.Context) ([]sandboxHandle, error) {
	var all []sandboxHandle
	var opts []microsandbox.SandboxListOption
	for {
		page, err := microsandbox.ListSandboxesWith(ctx, opts...)
		if err != nil {
			return nil, err
		}
		for _, handle := range page.Sandboxes {
			all = append(all, sdkHandle{handle})
		}
		if page.NextCursor == nil {
			return all, nil
		}
		opts = []microsandbox.SandboxListOption{microsandbox.WithListCursor(*page.NextCursor)}
	}
}

func (sdkRuntime) SnapshotCreate(ctx context.Context, opts microsandbox.SnapshotCreateOptions) (snapshotCapture, error) {
	artifact, err := microsandbox.Snapshot.Create(ctx, opts)
	if err != nil {
		return snapshotCapture{}, err
	}
	capture := snapshotCapture{ID: artifact.ID()}
	if update := artifact.HeadUpdate(); update != nil {
		capture.HeadChanged = update.Changed && update.Head == artifact.ID()
	}
	return capture, nil
}

func (sdkRuntime) SnapshotOpen(ctx context.Context, ref string) (snapshotArtifact, error) {
	artifact, err := microsandbox.Snapshot.Open(ctx, ref)
	if err != nil {
		return nil, err
	}
	return artifact, nil
}

func (sdkRuntime) SnapshotList(ctx context.Context) ([]snapshotHandle, error) {
	handles, err := microsandbox.Snapshot.List(ctx)
	if err != nil {
		return nil, err
	}
	all := make([]snapshotHandle, 0, len(handles))
	for _, handle := range handles {
		all = append(all, handle)
	}
	return all, nil
}

func (sdkRuntime) SnapshotHead(ctx context.Context, selector string) (string, error) {
	update, err := microsandbox.Snapshot.GroupHead(ctx, selector)
	if err != nil {
		return "", err
	}
	return update.Head, nil
}

func (sdkRuntime) SnapshotRemove(ctx context.Context, ref string) error {
	// Forced, because every capture descends from the head it superseded and
	// the runtime refuses to remove a member with indexed children otherwise.
	// The force overrides only that ancestry record: each member holds its
	// complete disk, hard-linked rather than referenced, so removing an
	// ancestor costs its descendants nothing, and the group still refuses to
	// remove a head while other members remain.
	return microsandbox.Snapshot.Remove(ctx, ref, true)
}

// sdkHandle is the SDK's handle, whose Connect answers with the manager's
// attachedSandbox rather than the SDK's concrete type.
type sdkHandle struct {
	*microsandbox.SandboxHandle
}

func (h sdkHandle) Connect(ctx context.Context) (attachedSandbox, error) {
	sb, err := h.SandboxHandle.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return sb, nil
}
