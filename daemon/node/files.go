package node

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// GuestFiles is the hub's file browser aimed at a topic's VM, answered from
// the guest's filesystem. The real implementation wraps the microsandbox
// SDK behind the sandbox build tags (daemon/sandbox/vm); this interface is
// what lets the node and the API route to it without carrying the SDK.
//
// Paths follow the daemon/files contract — a root the caller names, a path
// confined to it — with one addition: a relative root or path is resolved against the
// guest's home directory, because that is where a topic's clone lands and the
// node cannot know the guest home's absolute spelling from outside the guest.
type GuestFiles interface {
	// WriteClipboardImage writes a unique private copy under the image user's /tmp.
	WriteClipboardImage(ctx context.Context, ext string, content []byte) (string, error)

	// PinPath opens a descriptor whose resolved target and subsequent reads
	// cannot be retargeted through the caller's mutable path.
	PinPath(ctx context.Context, root, path string) (files.PinnedPath, error)
	// ResolvePath follows guest symlinks after validating lexical confinement.
	ResolvePath(ctx context.Context, root, path string) (string, error)
	// List answers one directory, sorted by name and capped at
	// files.MaxEntries with the truncation said, each entry with its git
	// status. A path that is not a directory is files.ErrNotADir.
	List(ctx context.Context, root, path string) (protocol.FileList, error)

	// Open opens a regular file for reading and answers its size. Anything
	// else is files.ErrNotAFile, and a file past files.MaxTransfer is
	// files.ErrTooLarge. The caller closes it.
	Open(ctx context.Context, root, path string) (io.ReadCloser, int64, error)

	// StatRange returns a version snapshot without the whole-file transfer cap.
	StatRange(ctx context.Context, root, path string) (files.RangeInfo, error)

	// OpenRange reads at most length bytes from offset, without the transfer cap.
	// Agents without offset support must return an error, never bytes from zero.
	OpenRange(ctx context.Context, root, path string, offset, length int64) (io.ReadCloser, error)

	// Head answers the file's content as it is committed at HEAD, and its
	// size; nothing committed at that path is files.ErrNotFound. The caller
	// closes it.
	Head(ctx context.Context, root, path string) (io.ReadCloser, int64, error)

	// Write lands body at path whole or not at all, into a parent that
	// exists. Without overwrite an existing file is files.ErrExists. A
	// non-empty etag is the version it means to replace: any other version,
	// or none, is files.ErrStale (files.Stale), and a symlink is refused
	// (files.Symlink). It answers the uploaded bytes' SHA-256 content
	// validator.
	Write(
		ctx context.Context, root, path string, body io.Reader, overwrite bool, etag string,
	) (string, error)

	// Delete removes a file, an empty directory, or — with recursive — a
	// tree. A symlink is removed, never followed; a directory with contents
	// is files.ErrNotEmpty without recursive.
	Delete(ctx context.Context, root, path string, recursive bool) error

	// Move renames or relocates path to to, both confined to root. An
	// occupied destination is files.ErrExists unless overwrite is set and both
	// are files; the root does not move and nothing moves into its own
	// descendant.
	Move(ctx context.Context, root, path, to string, overwrite bool) error

	// Create claims a new file or directory, creating missing parents. A
	// name already there is files.ErrExists.
	Create(ctx context.Context, root, path string, dir bool) error
}

// WriteClipboardImage stores a hub clipboard upload in the topic guest's
// filesystem, independently of its working directory.
func (n *Node) WriteClipboardImage(ctx context.Context, topicID, ext string, content []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		// Do not reserve a file for an interrupted request.
		return "", fmt.Errorf("write clipboard image: %w", err)
	}
	backend, _, err := n.topicFilesBackend(topicID)
	if err != nil {
		return "", err
	}
	at, err := backend.WriteClipboardImage(ctx, ext, content)
	if err != nil {
		return "", fmt.Errorf("write clipboard image in topic %s: %w", topicID, err)
	}
	return at, nil
}

// TopicFiles answers the browsing of one topic's workspace: the guest backend
// with the request re-aimed into the topic's VM. A VM that is not ready is
// refused; nothing is answered from this host's files.
func (n *Node) TopicFiles(topicID, root, path string) (GuestFiles, string, string, error) {
	backend, checkout, err := n.topicFilesBackend(topicID)
	if err != nil {
		return nil, "", "", err
	}

	root, path = reaimed(root, path, checkout)

	return backend, root, path, nil
}

// TopicFilesMove is TopicFiles for a move, which carries a second path: the
// destination is re-aimed with the same rule as the first, so a move never
// reaches the guest with one guest path and one host path.
func (n *Node) TopicFilesMove(
	topicID, root, path, to string,
) (guest GuestFiles, newRoot, newPath, newTo string, err error) {
	backend, checkout, err := n.topicFilesBackend(topicID)
	if err != nil {
		return nil, "", "", "", err
	}

	newRoot, newPath = reaimed(root, path, checkout)
	_, newTo = reaimed(root, to, checkout)

	return backend, newRoot, newPath, newTo, nil
}

// topicFilesBackend answers the guest backend that serves a topic's files and
// the host checkout its preparation recorded.
func (n *Node) topicFilesBackend(topicID string) (GuestFiles, string, error) {
	n.prepMu.Lock()
	preparation := n.prep[topicID]
	checkout := ""
	if preparation != nil {
		checkout = preparation.checkout
	}
	n.prepMu.Unlock()

	if preparation == nil {
		// The VM was reaped, or this node was reinstalled under the same id;
		// the operator finds out through the topic's lifecycle.
		return nil, "", fmt.Errorf("%w: the sandbox for this topic is not ready", ErrInvalid)
	}

	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		// A sandbox lifecycle can fail as incapable after publishing its
		// preparation record. File polling may still reach that failed topic;
		// without a manager it is not ready, exactly as a missing VM is not.
		return nil, "", fmt.Errorf("%w: the sandbox for this topic is not ready", ErrInvalid)
	}
	backend, ready := manager.GuestFiles(topicID, preparation.generation)
	if !ready {
		return nil, "", fmt.Errorf("%w: the sandbox for this topic is not ready", ErrInvalid)
	}

	return backend, checkout, nil
}

// reaimed points one root-and-path pair at the guest. Two shapes of root, told
// apart by the preparation's own record rather than by what happens to exist
// on this machine. The guard defends the caller's spelling of a guest path:
// the file browser's goto names any absolute directory, and /etc, /home and
// /usr all exist on the host too — stat-ing the root would rehome every one
// of them into a guest path nothing answers to. A root under the recorded
// host checkout is the pre-report case and is mapped onto the clone;
// everything else is already a guest path and travels verbatim. An empty root
// for an ad-hoc sandbox maps to the guest home. A preparation restored from the
// manager's inventory records no checkout and preserves reported guest paths.
func reaimed(root, path, checkout string) (string, string) {
	if checkout == "" && root != "" { // Absolute guest paths need no checkout mapping.
		return root, path
	}

	return rehomed(root, path, checkout)
}

// rehomed re-aims a host-checkout-rooted request at the clone inside the
// guest. A client browsing a sandboxed topic holds one of two roots: a guest
// directory, which travels verbatim; or the host checkout, a path that means
// nothing inside the VM. That one is mapped onto the clone's own directory,
// relative to the guest home: the same derivation OpenTerminal uses, because
// it is where preparation cloned the repo.
func rehomed(root, path, hostCwd string) (string, string) {
	// Ad-hoc topics have no directory; a relative dot is guest home.
	if hostCwd == "" && root == "" {
		if path == "" {
			return ".", "."
		}
		return ".", path
	}
	rel, ok := under(hostCwd, root)
	if !ok {
		return root, path
	}
	newRoot := filepath.Join(filepath.Base(hostCwd), rel)

	if relPath, ok := under(hostCwd, path); ok {
		return newRoot, filepath.Join(filepath.Base(hostCwd), relPath)
	}

	// A path outside the root it came with is the caller's mistake; it
	// travels as it is and the backend's confinement refuses it.
	return newRoot, path
}

// under answers where path sits inside root, by component, and whether it
// does at all.
func under(root, path string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}

	return rel, true
}
