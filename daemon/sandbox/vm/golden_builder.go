//go:build sandboxvm

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	goldenRootBytes   = int64(8 << 30)
	goldenVolumeBytes = int64(16 << 20)
	goldenPullTimeout = 10 * time.Minute
)

// UseGoldenImages binds image custody before startup recovery begins.
func (m *Manager) UseGoldenImages(index *builtimage.Index) { m.goldenImages = index }

type (
	goldenOutput struct {
		code           int
		stdout, stderr string
	}
	goldenGuest interface {
		Prepare(context.Context, *sandbox.Config) error
		Run(context.Context, string, []string, map[string]string, bool) (goldenOutput, error)
	}
)

func (m *Manager) BuildGolden(ctx context.Context, req GoldenRequest) (GoldenResult, error) {
	result := GoldenResult{}
	// Caller validation: no VM or image holder may exist without durable ownership.
	if req.Config == nil || req.Command.WorkingBytes <= 0 || req.Command.WorkingBytes > math.MaxInt64-goldenVolumeBytes-goldenRootBytes || req.Build.VMName != "distributed-golden-"+golden.KeyHash(req.Build.Key)+"-"+req.Build.ID {
		return result, errors.New("invalid golden builder ownership or capacity")
	}
	if m.storage == nil || m.goldenImages == nil {
		return result, errors.New("golden builder storage or image index is not configured")
	}
	ref, built, err := m.goldenImages.Acquire(ctx, "golden:"+golden.KeyHash(req.Build.Key), req.Command.Image.Digest)
	if err != nil {
		return result, fmt.Errorf("hold golden builder image: %w", err)
	}
	if !built {
		ref = req.Command.Image.DeclaredImage
		if ref == "" {
			ref = req.DefaultImage
		}
	}
	digest, err := m.runtime.ImageDigest(ctx, ref)
	if err != nil || digest == "" || digest != req.Command.Image.Digest {
		// Image identity: never fetch a builder root or boot a different cached tag.
		result.Deferred = "Docker cache VM image is not cached at the requested digest"
		return result, nil //nolint:nilerr // Cache misses defer this set rather than recording a failed build.
	}
	cfg := &sandbox.Config{
		ResolvedImage: ref, CPUs: req.Config.CPUs, Memory: req.Config.Memory, Network: req.Config.Network, GuestRegistries: req.Command.GuestRegistries, Project: req.Command.Project,
		ManagedStorage: &protocol.SandboxStorageCommand{Settings: protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{RootBytes: goldenRootBytes, WorkingBytes: req.Command.WorkingBytes, VolumeBytes: goldenVolumeBytes}}},
	}
	// Only explicit project egress and registry access cross this boundary. No
	// checkout mounts, environment, OAuth, setup commands or project secrets do.
	cfg.Network.Allow = append([]string(nil), cfg.Network.Allow...)
	if host := goldenEndpointAllow(req.Endpoint); host != "" {
		cfg.Network.Allow = append(cfg.Network.Allow, host)
	}
	opts, err := createOptions(cfg, "", "", m.guestImage, nil, nil, nil, nil, nil, protocol.SandboxLogOff)
	if err != nil {
		return result, err
	}
	logs, err := m.logDir(req.Build.VMName)
	if err != nil {
		return result, err
	}
	m.mu.Lock()
	m.rootReservations[req.Build.VMName] = goldenRootBytes
	m.goldenReservations[req.Build.VMName] = req.Command.WorkingBytes + goldenVolumeBytes
	m.mu.Unlock()
	if err := m.storage.CheckAdmission(ctx); err != nil {
		result.Deferred = "Docker cache disk admission refused: " + err.Error()
		return result, nil //nolint:nilerr // Admission refusals defer this set rather than recording a failed build.
	}
	dir, err := e2fsprogsDir()
	if err != nil {
		return result, err
	}
	result.Tools = storage.E2FS{Dir: dir}
	result.DiskPath = filepath.Join(req.Build.Directory, "working.ext4")
	volumes := filepath.Join(req.Build.Directory, "volumes.ext4")
	if err := result.Tools.Create(ctx, result.DiskPath, req.Command.WorkingBytes, storage.Layout(storage.Working)); err != nil {
		return result, fmt.Errorf("create golden working disk: %w", err)
	}
	if err := result.Tools.Create(ctx, volumes, goldenVolumeBytes, storage.Layout(storage.Volumes)); err != nil {
		return result, fmt.Errorf("create golden volumes disk: %w", err)
	}
	opts = append(opts, microsandbox.WithPullPolicy(microsandbox.PullPolicyNever), microsandbox.WithLogDir(logs), microsandbox.WithMounts(map[string]microsandbox.MountConfig{
		DockerWorkingMount: microsandbox.Mount.Disk(result.DiskPath, microsandbox.DiskOptions{Format: "raw", Fstype: "ext4"}),
		DockerVolumesMount: microsandbox.Mount.Disk(volumes, microsandbox.DiskOptions{Format: "raw", Fstype: "ext4"}),
	}))
	sb, err := m.runtime.CreateSandbox(ctx, req.Build.VMName, opts...)
	if err != nil {
		return result, fmt.Errorf("boot Docker cache VM: %w", err)
	}
	m.adoptMachine(req.Build.VMName)
	m.mu.Lock()
	m.attached[req.Build.VMName] = sb
	m.mu.Unlock()
	guest, err := m.runtime.GoldenGuest(sb)
	if err != nil {
		return result, fmt.Errorf("connect golden builder guest: %w", err)
	}
	if err := guest.Prepare(ctx, cfg); err != nil {
		return result, fmt.Errorf("prepare Docker cache guest: %w", err)
	}
	env := map[string]string{"DISTRIBUTED_ENDPOINT": req.Endpoint, "DISTRIBUTED_VAULT_TOKEN": req.Bearer}
	for _, ref := range req.Refs {
		pullCtx, cancel := context.WithTimeout(ctx, goldenPullTimeout)
		out, pullErr := guest.Run(pullCtx, "docker", []string{"pull", "--quiet", ref}, env, false)
		cancel()
		if ctx.Err() != nil {
			return result, fmt.Errorf("pull golden builder image: %w", ctx.Err())
		}
		skipped, err := goldenPullResult(out, pullErr, req.Command.WorkingBytes)
		if err != nil {
			return result, err
		}
		if skipped {
			result.Skipped = append(result.Skipped, ref)
		}
	}
	if len(req.Refs) == 0 || len(result.Skipped) == len(req.Refs) {
		return result, errors.New("all Docker cache image pulls failed")
	}
	marker, err := json.Marshal(struct {
		ID   string   `json:"id"`
		Refs []string `json:"refs"`
	}{req.Build.ID, req.Refs})
	if err != nil {
		return result, fmt.Errorf("encode golden marker: %w", err)
	}
	// No output from a pull or helper is ever included in a report: a registry
	// or credential helper may echo a capability or a token in its diagnostics.
	commands := []struct {
		command string
		args    []string
	}{
		{"/bin/sh", []string{"-c", `printf '%s' "$1" > /var/lib/distributed-docker/golden.json`, "golden", string(marker)}},
		{"systemctl", []string{"stop", "docker.service", "docker.socket", "containerd.service"}},
		{"rm", []string{"-f", "/var/lib/distributed-docker/docker/engine-id"}},
		{"sync", nil},
	}
	for _, command := range commands {
		out, err := guest.Run(ctx, command.command, command.args, nil, true)
		if err != nil {
			return result, fmt.Errorf("docker cache guest command %s (exit %d): %w", command.command, out.code, err)
		}
		if out.code != 0 {
			return result, fmt.Errorf("docker cache guest command %s failed with exit %d", command.command, out.code)
		}
	}
	return result, nil
}

func goldenPullResult(out goldenOutput, err error, capacity int64) (bool, error) {
	diagnostic := out.stdout + out.stderr
	if err != nil {
		diagnostic += err.Error()
	}
	// Capacity failures invalidate the whole candidate, never a partial success.
	if errors.Is(err, syscall.ENOSPC) || strings.Contains(strings.ToLower(diagnostic), "no space left on device") {
		return false, fmt.Errorf("docker cache exceeds working disk capacity %d bytes", capacity)
	}
	return err != nil || out.code != 0, nil //nolint:nilerr // Individual pull failures are skipped, never reported with credential-bearing output.
}

func goldenEndpointAllow(endpoint string) string {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return ""
	} // Caller validation: invalid endpoints grant no egress.
	return parsed.Host
}

// CleanupGolden confirms shutdown and runtime removal before releasing custody.
// It deliberately leaves all builder files for ShrinkAndInstall and FinishBuild.
func (m *Manager) CleanupGolden(ctx context.Context, build golden.Build) error {
	name := build.VMName
	if name != "distributed-golden-"+golden.KeyHash(build.Key)+"-"+build.ID {
		return errors.New("invalid golden cleanup identity")
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if err != nil && !microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return fmt.Errorf("find golden VM: %w", err)
	}
	// A reboot or a previous cleanup may already have stopped the definition.
	// Only running definitions need a shutdown request; removal still confirms detach.
	if err == nil && handle.Status() != microsandbox.SandboxStatusStopped && handle.Status() != microsandbox.SandboxStatusCrashed {
		stopCtx, cancel := context.WithTimeout(ctx, vmStopTimeout)
		stopErr := handle.Stop(stopCtx)
		cancel()
		if stopErr != nil {
			return fmt.Errorf("stop golden VM: %w", stopErr)
		}
	}
	m.mu.Lock()
	attached := m.attached[name]
	m.mu.Unlock()
	if attached != nil {
		if err := attached.Close(); err != nil {
			return fmt.Errorf("release golden VM connection: %w", err)
		}
		m.mu.Lock()
		delete(m.attached, name)
		m.mu.Unlock()
	}
	if err := m.runtime.RemoveSandbox(ctx, name); err != nil && !microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return fmt.Errorf("remove golden VM: %w", err)
	}
	snapshots, err := m.runtime.SnapshotList(ctx)
	if err != nil {
		return fmt.Errorf("list golden root snapshots: %w", err)
	}
	var members []string
	for _, snapshot := range snapshots {
		if group := snapshot.Group(); group != nil && *group == name {
			members = append(members, snapshot.ID())
		}
	}
	if len(members) > 0 {
		head, err := m.runtime.SnapshotHead(ctx, name)
		if err != nil {
			return fmt.Errorf("find golden root snapshot head: %w", err)
		}
		// The runtime refuses head removal until every other member is gone.
		for _, id := range members {
			if id == head {
				continue
			}
			if err := m.runtime.SnapshotRemove(ctx, name+":"+id); err != nil {
				return fmt.Errorf("remove golden root snapshot: %w", err)
			}
		}
		if err := m.runtime.SnapshotRemove(ctx, name+":"+head); err != nil {
			return fmt.Errorf("remove golden root snapshot head: %w", err)
		}
	}
	if m.goldenImages != nil {
		err := m.goldenImages.Release(ctx, "golden:"+golden.KeyHash(build.Key), func(ref string) error {
			return m.RemoveImage(ctx, ref, false)
		})
		if err != nil {
			return fmt.Errorf("release golden builder image: %w", err)
		}
	}
	m.mu.Lock()
	delete(m.rootReservations, name)
	delete(m.goldenReservations, name)
	m.mu.Unlock()
	return nil
}
