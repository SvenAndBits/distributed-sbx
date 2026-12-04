// Package nodetest holds a sandbox manager for tests that run a real node
// without the VM runtime. Every topic runs in a sandbox, so a node with no
// manager refuses every topic; this one answers as if each topic's VM were
// running, and serves guest files from this machine's disk.
package nodetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// ReadySandbox is a SandboxManager whose every topic has a running VM: argv
// wraps transparently so an in-guest spawn starts on this machine, and the
// file browser lands on Files.
type ReadySandbox struct {
	// Topics is what a reconcile reattaches: the node restores a ready
	// preparation for each.
	Topics []string

	// Files is what GuestFiles answers with.
	Files node.GuestFiles

	// Shell, when set, is what GuestShell answers with.
	Shell guestshell.Shell

	// Root, when set, is what GuestRootShell answers with.
	Root node.RootShell
}

// Use wires the manager into n with the default catalog and fixed clone and
// registry credentials, then reattaches its topics.
func Use(ctx context.Context, n *node.Node, manager ReadySandbox) error {
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		return fmt.Errorf("default catalog: %w", err)
	}
	n.UseSandbox(manager, catalog,
		func(context.Context, string) (node.CloneCredential, error) {
			return node.CloneCredential{Repo: "acme/widgets", Token: "ghp_test", Present: true}, nil
		},
		func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
			return node.RegistryCredential{Username: "acme", Token: "dckr_pat", Present: true}, nil
		})
	if err := n.ReconcileSandboxes(ctx); err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}
	return nil
}

func (r ReadySandbox) Reconcile(context.Context) ([]vm.Reconciled, error) {
	found := make([]vm.Reconciled, 0, len(r.Topics))
	for _, topic := range r.Topics {
		found = append(found, vm.Reconciled{Topic: topic})
	}

	return found, nil
}

// Inventory answers an empty machine: this manager created no VM to reap.
func (ReadySandbox) Inventory(context.Context) ([]vm.TopicResources, error) { return nil, nil }

func (ReadySandbox) GuestBaseVersion(string, uint64) string { return "" }

func (ReadySandbox) ImageDigest(context.Context, string) (string, error) {
	return "sha256:" + strings.Repeat("0", 64), nil
}

func (ReadySandbox) RemoveImage(context.Context, string, bool) error { return nil }

func (ReadySandbox) Prepare(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, *vm.RegistryAuth, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return nil
}

func (ReadySandbox) SoftReset(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return nil
}

func (ReadySandbox) State(context.Context, string, uint64) (vm.State, error) {
	return vm.StateRunning, nil
}

func (ReadySandbox) Archive(context.Context, string, uint64) error { return nil }

func (ReadySandbox) Delete(context.Context, string, uint64) error { return nil }

func (ReadySandbox) GuestArgv(_ string, _ uint64, argv []string, _, _ string, _ map[string]string) ([]string, bool) {
	return argv, true
}

func (ReadySandbox) Sandboxed(string, uint64) bool { return true }

func (r ReadySandbox) GuestFiles(string, uint64) (node.GuestFiles, bool) {
	return r.Files, r.Files != nil
}

// GuestShell is not ready without a Shell.
func (r ReadySandbox) GuestShell(string, uint64) (guestshell.Shell, bool) {
	return r.Shell, r.Shell != nil
}

// GuestRootShell is not ready without a Root.
func (r ReadySandbox) GuestRootShell(string, uint64) (node.RootShell, bool) {
	return r.Root, r.Root != nil
}

func (ReadySandbox) Detach(context.Context) error { return nil }

func (ReadySandbox) GuestRelay(string, uint64) (vm.RelayTarget, bool) { return nil, false }

// errDiskFiles refuses the operations DiskFiles does not serve.
var errDiskFiles = errors.New("the disk guest fixture serves reads only")

// DiskFiles is a guest file backend answered from this machine's disk, for
// tests whose subject is the HTTP around the guest's bytes — ranges,
// validators, details and media links. Paths are used as given: the guest's
// confinement is not what these tests exercise.
type DiskFiles struct{}

func (DiskFiles) Open(_ context.Context, _, path string) (io.ReadCloser, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("open %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		return nil, 0, errors.Join(fmt.Errorf("stat %s: %w", path, err), f.Close())
	}
	return f, info.Size(), nil
}

func (DiskFiles) StatRange(_ context.Context, _, path string) (files.RangeInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return files.RangeInfo{}, fmt.Errorf("stat %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return files.RangeInfo{}, fmt.Errorf("stat %s: no inode", path)
	}
	inode := stat.Ino
	return files.RangeInfo{
		Inode: inode, Size: info.Size(), ModTime: info.ModTime(),
		Token: files.RangeToken(inode, info.Size(), info.ModTime()),
	}, nil
}

func (DiskFiles) OpenRange(_ context.Context, _, path string, offset, length int64) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(f, offset, length), f}, nil
}

func (DiskFiles) ResolvePath(_ context.Context, _, path string) (string, error) { return path, nil }

func (DiskFiles) PinPath(_ context.Context, _, path string) (files.PinnedPath, error) {
	return diskPin(path), nil
}

func (DiskFiles) WriteClipboardImage(context.Context, string, []byte) (string, error) {
	return "", errDiskFiles
}

func (DiskFiles) List(context.Context, string, string) (protocol.FileList, error) {
	return protocol.FileList{}, errDiskFiles
}

func (DiskFiles) Head(context.Context, string, string) (io.ReadCloser, int64, error) {
	return nil, 0, errDiskFiles
}

func (DiskFiles) Write(context.Context, string, string, io.Reader, bool, string) (string, error) {
	return "", errDiskFiles
}

func (DiskFiles) Delete(context.Context, string, string, bool) error { return errDiskFiles }

func (DiskFiles) Move(context.Context, string, string, string, bool) error { return errDiskFiles }

func (DiskFiles) Create(context.Context, string, string, bool) error { return errDiskFiles }

// diskPin names the path itself: a local file has no guest descriptor to hold.
type diskPin string

func (p diskPin) ResolvedPath() string      { return string(p) }
func (p diskPin) DescriptorPath() string    { return string(p) }
func (diskPin) Close(context.Context) error { return nil }
