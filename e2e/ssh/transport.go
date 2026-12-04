//go:build linux || darwin

package sshproof

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sshagent"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// LocalAgent proves the ordinary-process transport, not VM identity. Its hub
// lifecycle record explicitly belongs to this fixture's enrolled control link.
// The production converter and hub signer handle every request; no keyring or
// test signer stands in for the hub.
func LocalAgent(t *testing.T, ctx context.Context, hub *Hub) (string, sshkeys.Application, func()) {
	t.Helper()
	control, nodeID := hub.ConnectControl(t, ctx)
	const topic = "ssh-host-transport"
	project, err := hub.Store.ResolveProject(ctx, projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "fixture/module"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Store.CreateTopicLifecycle(ctx, store.Topic{ID: topic, NodeID: nodeID, ProjectID: project.ProjectID, Name: "SSH transport", Dir: "/fixture", ImageTag: vm.ManagedSandboxBaseVersion}, "transport-operation", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "distributed-ssh-agent")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./daemon/cmd/distributed-ssh-agent")
	build.Dir = Root(t)
	build.Env = append(processEnvironment(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build checkout helper in CI: %v\n%s", err, output)
	}
	dir, err := os.MkdirTemp("", "ssh-flow-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	helper := exec.CommandContext(ctx, binary, "--runtime-dir", dir)
	helper.Env = processEnvironment()
	helper.Stderr = io.Discard // The helper emits a fixed exit diagnostic only.
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	var waited sync.Once
	var waitErr error
	wait := func() error {
		waited.Do(func() { waitErr = helper.Wait() })
		if waitErr != nil {
			return fmt.Errorf("wait for SSH transport proof helper: %w", waitErr)
		}
		return nil
	}
	t.Cleanup(func() {
		killErr := helper.Process.Kill()
		if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			t.Error(killErr)
		}
		err := wait()
		var exit *exec.ExitError
		if err != nil && (killErr != nil || !errors.As(err, &exit)) {
			t.Error(err)
		}
	})
	line, err := bufio.NewReader(io.LimitReader(stdout, sshagent.MaxAnnouncement)).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, sshagent.AnnouncementPrefix)), 10, 16)
	if err != nil || port == 0 || !strings.HasPrefix(line, sshagent.AnnouncementPrefix) {
		t.Fatal("helper did not announce a bounded numeric listener")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10)))
	if err != nil {
		t.Fatal(err)
	}
	state, err := control.SSHContext(ctx, topic, 1)
	if err != nil || state.Pending == nil {
		t.Fatal("hub did not capture the host transport fixture's public snapshot")
	}
	binding := state.Pending.Binding
	binding.BootID = "host-process-transport-proof"
	var applied sshkeys.Application
	if err := sshagent.ConnectBroker(ctx, conn, func(ctx context.Context) error {
		var err error
		applied, err = control.ApplySSH(ctx, topic, binding)
		if err != nil {
			return fmt.Errorf("acknowledge host transport SSH application: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- sshagent.ServeBroker(ctx, conn, func(ctx context.Context) error { return ctx.Err() }, func(ctx context.Context, payload []byte) ([]byte, error) {
			return node.HandleSSHAgentRequest(ctx, control, topic, applied, payload)
		})
	}()
	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
			if err := <-serverDone; err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			if err := wait(); err != nil {
				t.Error("keyless helper did not exit cleanly after broker EOF")
			}
		})
	}
	t.Cleanup(shutdown)
	return filepath.Join(dir, sshagent.SocketName), applied, shutdown
}

var _ node.SSHAuthority = (*hublink.Control)(nil)
