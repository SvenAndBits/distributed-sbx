//go:build unix

package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestCheckoutReadCanceledGitCanRetryUnlessExplicitlyRetired(t *testing.T) {
	for _, retired := range []bool{false, true} {
		t.Run(map[bool]string{false: "retryable", true: "retired"}[retired], func(t *testing.T) {
			n, _, _, command, _ := cacheFixture(t, nil)
			source := &protocol.RepositorySource{HTTPSCloneURL: "https://github.com/acme/api.git", SSHCloneURL: "git@github.com:acme/api.git"}
			if out, err := exec.CommandContext(t.Context(), "git", "-C", command.Dir, "remote", "set-url", "origin", source.HTTPSCloneURL).CombinedOutput(); err != nil {
				t.Fatalf("set origin: %v %s", err, out)
			}
			config := filepath.Join(command.Dir, ".git", "config")
			original, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(config); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(config, 0o600); err != nil {
				t.Fatal(err)
			}
			// The real Git process opens its config FIFO for reading. Opening
			// the writer acknowledges that exact point; withholding bytes keeps
			// Git blocked inside inspection until CommandContext cancels it.
			type opened struct {
				file *os.File
				err  error
			}
			writer := make(chan opened, 1)
			ctx, cancel := context.WithCancel(t.Context())
			var pipe *os.File
			writerJoined := false
			t.Cleanup(func() {
				cancel()
				if !writerJoined {
					// Unblock fixture setup too if Git failed before opening config.
					rescue, err := os.OpenFile(config, os.O_RDWR|syscall.O_NONBLOCK, 0)
					if err != nil {
						t.Error(err)
					} else {
						defer rescue.Close() //nolint:errcheck // fixture failure recovery
					}
					pipe = cacheReceive(t, writer).file
				}
				if pipe != nil {
					if err := pipe.Close(); err != nil {
						t.Error(err)
					}
				}
				n.EndCheckoutRead("canceled-git")
			})
			go func() {
				file, err := os.OpenFile(config, os.O_WRONLY, 0)
				writer <- opened{file, err}
			}()
			result := make(chan error, 1)
			go func() {
				_, err := n.SandboxFileForOperation(ctx, "canceled-git", "topic", command.Dir, command.Project, source)
				result <- err
			}()
			connection := cacheReceive(t, writer)
			writerJoined = true
			pipe = connection.file
			if connection.err != nil {
				t.Fatal(connection.err)
			}
			if n.checkoutLock(command.Dir).TryLock() {
				t.Fatal("Git inspection did not hold the shared checkout lock")
			}
			if retired {
				n.EndCheckoutRead("canceled-git")
				if n.checkoutLock(command.Dir).TryLock() {
					t.Fatal("explicit release unlocked an active Git inspection")
				}
			}
			cancel()
			if err := cacheReceive(t, result); err == nil || ctx.Err() != context.Canceled {
				t.Fatalf("Git inspection was not canceled: %v, context %v", err, ctx.Err())
			}
			if !n.checkoutLock(command.Dir).TryLock() {
				t.Fatal("canceled inspection retained the shared lock")
			}
			n.checkoutLock(command.Dir).Unlock()
			if err := os.Remove(config); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(config, original, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = n.SandboxFileForOperation(t.Context(), "canceled-git", "topic", command.Dir, command.Project, source)
			if retired {
				if err == nil || !strings.Contains(err.Error(), "canceled") {
					t.Fatalf("explicit retirement lost its fence: %v", err)
				}
			} else {
				if err != nil {
					t.Fatalf("same-operation redelivery after canceled Git: %v", err)
				}
				if n.checkoutLock(command.Dir).TryLock() {
					t.Fatal("successful redelivery did not retain its read interval")
				}
			}
		})
	}
}
