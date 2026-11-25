//go:build sandboxvm

package vm

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// Samples are relative to the actual SDK boot callback, before the image's
// 90-second service limit. They observe a pending startup, never extend it.
const (
	managedDockerFirstProfile  = 30 * time.Second
	managedDockerSecondProfile = 60 * time.Second
	managedDockerProfileBudget = 10 * time.Second
	managedDockerProfileBytes  = 4 << 20 // Stream bounded stacks and /proc directly to disk.
	managedDockerProfileTasks  = 64      // Bound one guest's thread inventory.
	managedDockerStackBytes    = 1 << 20 // Oversized stacks are explicitly incomplete.
)

//go:embed managed_docker_profile_test.sh
var managedDockerProfileScript string

// This test-only decorator receives the native handle before Manager.create's
// readiness call. No lookup loop, production callback or second connection.
type managedDockerObservedRuntime struct {
	vmRuntime
	created func(context.Context, attachedSandbox)
}

func (r managedDockerObservedRuntime) CreateSandbox(ctx context.Context, name string, opts ...microsandbox.SandboxOption) (attachedSandbox, error) {
	sb, err := r.vmRuntime.CreateSandbox(ctx, name, opts...)
	if err == nil { // Observe only a successful SDK boot, with a usable handle.
		r.created(ctx, sb)
	}
	return sb, err
}

type managedDockerObserver struct {
	cancel context.CancelFunc
	done   <-chan error
}

// The caller joins before its phase returns (including Fatal) and before Delete.
func startManagedDockerObserver(ctx context.Context, root, phase string, times []time.Duration, run func(context.Context, io.Writer) error) managedDockerObserver {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		var result error
		for i, at := range times {
			// Lifecycle cancellation closes admission even if a timer is also ready.
			if ctx.Err() != nil {
				break
			}
			timer := time.NewTimer(time.Until(started.Add(at)))
			select {
			case <-ctx.Done():
				timer.Stop()
				done <- result
				return
			case <-timer.C:
			}
			if ctx.Err() != nil { // Do not launch a guest exec after lifecycle completion.
				break
			}
			path := filepath.Join(root, fmt.Sprintf("docker-startup-%s-%d.log", phase, i+1))
			file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				result = errors.Join(result, fmt.Errorf("create startup profile %s: %w", path, err))
				break
			}
			_, headerErr := fmt.Fprintf(file, "phase=%s sample=%d elapsed=%s\n", phase, i+1, time.Since(started))
			if headerErr != nil { // Do not launch a probe whose evidence cannot be written.
				result = errors.Join(result, headerErr, file.Close())
				break
			}
			probeCtx, probeCancel := context.WithTimeout(ctx, managedDockerProfileBudget)
			err = run(probeCtx, file)
			probeCancel()
			// Preserve partial observations and an explicit failure on cancellation.
			_, reportErr := fmt.Fprintf(file, "\nprofile result: %v\n", err)
			result = errors.Join(result, headerErr, err, reportErr, file.Close())
		}
		done <- result
	}()
	return managedDockerObserver{cancel: cancel, done: done}
}

func (o managedDockerObserver) stop() error {
	o.cancel()
	return <-o.done
}

// Stream partial observations to the host log root rather than losing collected
// output when readiness/cancellation ends the observation. Close alone does not
// stop an SDK exec: cancellation explicitly kills and joins its process group.
func collectManagedDockerProfile(ctx context.Context, sb *microsandbox.Sandbox, w io.Writer) (resultErr error) {
	args := []string{
		"-c", managedDockerProfileScript, "docker-startup-profile",
		strconv.Itoa(diagnosticsTail), strconv.Itoa(managedDockerProfileTasks), strconv.Itoa(managedDockerStackBytes),
	}
	handle, err := sb.ExecStream(ctx, "/bin/bash", args, microsandbox.WithExecUser("0"), microsandbox.WithExecTimeout(managedDockerProfileBudget))
	if err != nil {
		return fmt.Errorf("start Docker profile: %w", err)
	}
	terminal := false
	defer func() {
		if !terminal { // An interrupted observer still owns a guest exec, not the VM.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), managedDockerProfileBudget)
			defer cancel()
			killErr := handle.Kill(cleanup)
			_, waitErr := handle.Wait(cleanup)
			resultErr = errors.Join(resultErr, killErr, waitErr)
		}
		resultErr = errors.Join(resultErr, handle.Close())
	}()
	remaining := managedDockerProfileBytes
	for {
		event, err := handle.Recv(ctx)
		if err != nil {
			return fmt.Errorf("receive Docker profile: %w", err)
		}
		switch event.Kind {
		case microsandbox.ExecEventStdout, microsandbox.ExecEventStderr:
			if len(event.Data) > remaining { // Bound untrusted guest output; never silently truncate it.
				return fmt.Errorf("Docker startup profile exceeds %d bytes", managedDockerProfileBytes)
			}
			if _, err := w.Write(event.Data); err != nil {
				return fmt.Errorf("write Docker startup profile: %w", err)
			}
			remaining -= len(event.Data)
		case microsandbox.ExecEventExited:
			terminal = true
			if event.ExitCode != 0 {
				resultErr = fmt.Errorf("Docker startup profile exited %d", event.ExitCode)
			}
		case microsandbox.ExecEventFailed:
			terminal = true
			return fmt.Errorf("Docker startup profile did not start: %v", event.Failure)
		case microsandbox.ExecEventDone:
			if !terminal { // A stream ending is not proof that its guest process exited.
				return errors.New("Docker startup profile ended without exit evidence")
			}
			return resultErr
		}
	}
}
