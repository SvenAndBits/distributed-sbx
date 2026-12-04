//go:build sandboxvm

package vm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/files"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// One real VM exercises normal release, cancellation, a real SDK stdin failure,
// and a live process that accepts release but does not exit. No provider runs.
func TestPinnedGuestFileCleanup(t *testing.T) {
	sandboxtest.Require(t)
	archive := os.Getenv(managedImageArchiveEnv)
	if archive == "" {
		t.Fatalf("%s is required; run make sandbox-docker", managedImageArchiveEnv)
	}
	m, ctx := newManager(t)
	image, err := LocateGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	m.UseGuestImage(image)
	if _, err := microsandbox.Image.Load(ctx, archive, managedImage); err != nil {
		t.Fatal(err)
	}
	const topic = "tpc_pinned_file_cleanup"
	const path = "/tmp/pinned-file-cleanup"
	owns(t, m, topic)
	cpus, memory := 1, 512
	if err := m.Create(ctx, topic, 1, &sandbox.Config{ResolvedImage: managedImage, CPUs: &cpus, Memory: &memory}, noCheckout, nil, nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
		t.Fatal(err)
	}
	sb, err := m.Sandbox(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.FS().WriteString(ctx, path, "ordinary pinned bytes"); err != nil {
		t.Fatal(err)
	}
	backend := NewFiles(sb)
	for _, failure := range []string{"graceful", "cancelled", "closed stdin", "unresponsive holder"} {
		t.Run(failure, func(t *testing.T) {
			var pinned *pinnedGuestPath
			if failure == "unresponsive holder" {
				// After either a release line or EOF, this real holder stops
				// itself instead of exiting. Only termination can release its FD.
				h, err := sb.ExecStream(ctx, "/bin/sh", []string{"-c", `exec 3< "$1"; printf 'ready\n'; IFS= read -r release; kill -STOP $$`, "stuck-file-holder", path}, microsandbox.WithExecStdinPipe(), microsandbox.WithExecUser("0"))
				if err != nil {
					t.Fatal(err)
				}
				pinned = &pinnedGuestPath{handle: h, stdin: h.TakeStdin(), resolved: path}
				var ready []byte
				for pinned.pid == 0 || !bytes.Contains(ready, []byte("ready\n")) {
					event, err := h.Recv(ctx)
					if err != nil {
						t.Fatal(err)
					}
					switch event.Kind {
					case microsandbox.ExecEventStarted:
						pinned.pid = event.PID
					case microsandbox.ExecEventStdout:
						ready = append(ready, event.Data...)
					case microsandbox.ExecEventExited, microsandbox.ExecEventFailed, microsandbox.ExecEventDone:
						t.Fatalf("holder exited before readiness: %+v", event)
					}
				}
			} else {
				owned, err := backend.PinPath(ctx, "/", path)
				if err != nil {
					t.Fatal(err)
				}
				pinned = owned.(*pinnedGuestPath)
			}
			// The VM owner is also registered above: even a failed assertion
			// cannot leave a guest process or its open descriptor on this machine.
			before, err := backend.StatRange(ctx, "/", pinned.DescriptorPath())
			if err != nil || before.Size != int64(len("ordinary pinned bytes")) {
				t.Fatalf("descriptor precondition: %+v %v", before, err)
			}
			closeCtx := ctx
			if failure == "cancelled" {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				closeCtx = cancelled
			}
			if failure == "closed stdin" {
				// Deliberately close the real SDK pipe as a precondition. Production
				// cleanup never uses this uncancellable API.
				if err := pinned.stdin.Close(); err != nil {
					t.Fatal(err)
				}
			}
			closeErr := pinned.Close(closeCtx)
			switch failure {
			case "graceful", "cancelled":
				if closeErr != nil {
					t.Fatal(closeErr)
				}
			case "closed stdin":
				if closeErr == nil {
					t.Fatal("stdin release failure was hidden")
				}
			case "unresponsive holder":
				if !errors.Is(closeErr, context.DeadlineExceeded) {
					t.Fatalf("graceful wait failure = %v", closeErr)
				}
			}
			if !pinned.terminal {
				t.Fatal("holder exit was not confirmed")
			}
			if _, err := backend.StatRange(ctx, "/", pinned.DescriptorPath()); !errors.Is(err, files.ErrNotFound) {
				t.Fatalf("holder descriptor survived cleanup: %v", err)
			}
			if _, err := pinned.handle.ID(); err == nil {
				t.Fatal("joined SDK handle was not released")
			}
		})
	}
}
