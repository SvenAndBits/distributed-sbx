//go:build sandboxvm

package vm

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// newManager returns a manager and a context bounded well inside the suite's
// own timeout, so a hung boot is reported by the test that hung rather than by
// a panicking test binary.
func newManager(t *testing.T) (*Manager, context.Context) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	t.Cleanup(cancel)
	m := NewManager()
	m.UseLogRoot(sandboxtest.LogRoot(t))
	return m, ctx
}

// owns registers the cleanup that takes a topic's VM and snapshot away. Its own
// context, because the test's is cancelled by the time cleanup runs when the
// failure was a timeout, and a VM left behind holds a machine's memory.
func owns(t *testing.T, m *Manager, topic string) {
	t.Helper()
	// Caller validation: never address a log directory for an invalid topic.
	name, err := SandboxName(topic, 1)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		// Test diagnostics: observe the failed guest before Delete removes it.
		// The diagnostic budget cannot consume the independent shutdown budget below.
		if t.Failed() {
			t.Log(SandboxDiagnostics(m.logRoot, name))
			const diagnosticBudget = 10 * time.Second
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), diagnosticBudget)
			sb, err := m.Sandbox(topic, 1)
			if err != nil {
				t.Logf("guest cleanup diagnostics unavailable: %v", err)
			} else {
				out, err := managedGuestScript(ctx, sb, managedDockerFailureDiagnostics)
				if err != nil {
					t.Logf("guest cleanup diagnostics failed: %v", err)
				} else {
					t.Logf("guest cleanup diagnostics:\n%s", out)
				}
			}
			cancel()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 3*time.Minute)
		defer cancel()
		if err := m.Delete(ctx, topic, 1); err != nil {
			t.Errorf("cleaning up topic %s: %v\n%s", topic, err, SandboxDiagnostics(m.logRoot, name))
		}
		// Test diagnostics: successful VM deletion must not discard failure evidence.
		if t.Failed() {
			t.Logf("retained sandbox logs: %s", LogDir(m.logRoot, name))
			return
		}
		if err := os.RemoveAll(LogDir(m.logRoot, name)); err != nil {
			t.Errorf("removing the logs of topic %s: %v", topic, err)
		}
	})
}

// Read-only service state and the same last 80 journal entries used by the image's
// distributed-docker-check. managedGuestScript applies the existing output cap.
const managedDockerFailureDiagnostics = `set -eu
systemctl list-jobs --no-pager
systemctl show docker.service docker.socket containerd.service distributed-docker-storage.service --property=LoadState,ActiveState,SubState,Result,Job
journalctl --no-pager -b -u docker.service -u docker.socket -u containerd.service -u distributed-docker-storage.service -n 80 --output=short-monotonic
`

// managedDockerPhase measures the existing lifecycle context, never renewing it.
func managedDockerPhase(t *testing.T, ctx context.Context, name string, run func()) {
	t.Helper()
	started := time.Now()
	deadline, _ := ctx.Deadline() // The caller uses newManager's bounded context.
	t.Logf("phase %s started: remaining=%s", name, time.Until(deadline).Round(time.Millisecond))
	defer func() {
		t.Logf("phase %s finished: elapsed=%s remaining=%s context=%v", name,
			time.Since(started).Round(time.Millisecond), time.Until(deadline).Round(time.Millisecond), ctx.Err())
	}()
	run()
}

// noCheckout is the host checkout of a topic that exposes nothing.
const noCheckout = ""

// managedLogLevel is the runtime log level of the managed Docker lifecycle and
// cleanup tests. Their stops must be confirmed clean, and when the runtime
// refuses one, its own log is the only record of why its exit observer did not
// finish. These guests carry no credentials, so the sandbox CI job uploads
// their log directories when it fails.
const managedLogLevel = protocol.SandboxLogInfo

// The managed image the suite loads, as `docker save` wrote it. `make
// sandbox-docker` builds the recipe and exports this; the test refuses to run
// without it rather than pull a published image and prove a release.
const managedImageArchiveEnv = "DISTRIBUTED_MANAGED_IMAGE_ARCHIVE"

// managedImage is the reference the archive is loaded under.
const managedImage = "distributed-sandbox:managed-vm-test"

// TestManagedDockerLifecycle boots the managed sandbox image through the
// manager with Docker ON and walks the retention contract on real disks: a
// volume survives Stop (working disk gone, volumes kept), a boot with Docker
// OFF keeps both disks detached and runs no engine, ON brings the volume back,
// a force stop is recorded as unclean, and a confirmed purge is the only thing
// that empties the volume store.
func TestManagedDockerLifecycle(t *testing.T) {
	sandboxtest.Require(t)
	archive := os.Getenv(managedImageArchiveEnv)
	if archive == "" {
		t.Fatalf("%s is not set: it names the `docker save` archive of packaging/sandbox-image, which `make sandbox-docker` builds", managedImageArchiveEnv)
	}
	m, ctx := newManager(t)
	guest, err := LocateGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	m.UseGuestImage(guest)
	if err := m.OpenManagedStorage(ctx, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var prepared []protocol.SandboxStorageObservation
	m.SetStoragePreparedHandler(func(_ context.Context, _ string, _ uint64, observation protocol.SandboxStorageObservation) error {
		prepared = append(prepared, observation)
		return nil
	})
	managedDockerPhase(t, ctx, "image load", func() {
		if _, err := microsandbox.Image.Load(ctx, archive, managedImage); err != nil {
			t.Fatalf("loading %s: %v", archive, err)
		}
	})

	// One fixed topic name so a run killed mid-way leaves a VM or snapshot the
	// next run takes away, and never a provisioned root the fresh store below
	// would rightly refuse to pair with empty disks.
	const topic = "tpc_managed_docker"
	if err := m.Delete(ctx, topic, 1); err != nil {
		t.Fatalf("clearing a leftover %s: %v", topic, err)
	}
	owns(t, m, topic)
	var observer *managedDockerObserver
	joinObserver := func() {
		// A boot can fail before the SDK returns any native handle to observe.
		if observer != nil {
			if err := observer.stop(); err != nil {
				t.Logf("Docker startup observer: %v", err)
			}
			observer = nil
		}
	}
	// Cleanup registration is after owns, so even Fatal joins before VM deletion.
	t.Cleanup(joinObserver)
	bootNumber := 0
	m.runtime = managedDockerObservedRuntime{vmRuntime: m.runtime, created: func(ctx context.Context, attached attachedSandbox) {
		bootNumber++
		sb, err := sdkSandbox(attached)
		if err != nil {
			t.Logf("Docker startup observer unavailable: %v", err)
			return
		}
		root := LogDir(m.logRoot, attached.Name())
		o := startManagedDockerObserver(ctx, root, strconv.Itoa(bootNumber),
			[]time.Duration{managedDockerFirstProfile, managedDockerSecondProfile},
			func(ctx context.Context, w io.Writer) error { return collectManagedDockerProfile(ctx, sb, w) })
		observer = &o
		t.Logf("Docker startup profiles: %s/docker-startup-%d-*.log", root, bootNumber)
	}}
	observedBoot := func(phase string, run func()) {
		managedDockerPhase(t, ctx, phase, func() {
			defer joinObserver()
			run()
		})
	}
	command := protocol.SandboxStorageCommand{
		Settings: protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{
			RootBytes: 6 << 30, WorkingBytes: 2 << 30, VolumeBytes: 1 << 30,
		}},
		WorkingIdentity:   protocol.DockerWorkingResourceIdentity(topic, 1),
		VolumeIdentity:    protocol.DockerVolumeResourceIdentity(topic, 1),
		VolumeIncarnation: 1, HostReserveBytes: 1 << 30,
	}
	revision := uint64(0)
	boot := func(enabled bool) *sandbox.Config {
		revision++
		cpus, memory := 2, 2048
		cfg := &sandbox.Config{ResolvedImage: managedImage, CPUs: &cpus, Memory: &memory}
		settings := command
		settings.Settings.Enabled = enabled
		cfg.ManagedStorage, cfg.ManagedStorageRevision = &settings, revision
		return cfg
	}
	root := func(script string) string {
		t.Helper()
		sb, err := m.Sandbox(topic, 1)
		if err != nil {
			t.Fatal(err)
		}
		out, err := managedGuestScript(ctx, sb, script)
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return strings.TrimSpace(out)
	}
	observe := func() protocol.SandboxStorageObservation {
		t.Helper()
		observation, err := m.ObserveStorage(ctx, topic, 1)
		if err != nil {
			t.Fatal(err)
		}
		return observation
	}

	// A fresh boot with Docker ON: the engine is ready on the two ext4 disks
	// before Create returns, and hubd heard about the volume store before it.
	observedBoot("create", func() {
		if err := m.Create(ctx, topic, 1, boot(true), noCheckout, nil, nil, nil, nil, nil, managedLogLevel); err != nil {
			t.Fatalf("create: %v", err)
		}
	})
	if len(prepared) != 1 || prepared[0].Volumes.CapacityBytes == nil || prepared[0].Docker != nil {
		t.Fatalf("hub acknowledgment before boot = %+v", prepared)
	}
	if got := root("docker info --format '{{.Driver}} {{.DockerRootDir}}'"); got != "overlay2 "+DockerWorkingMount+"/docker" {
		t.Fatalf("docker info = %q", got)
	}
	root("docker volume create --label proof=kept proof >/dev/null && echo survives > " + DockerVolumesMount + "/proof/_data/file")
	if got := observe(); got.Docker == nil || got.Docker.Health != "ready" || got.Working.GuestUsedBytes == nil || got.Volumes.GuestUsedBytes == nil {
		t.Fatalf("live observation = %+v", got)
	}
	managedDockerPhase(t, ctx, "published port proof", func() {
		publishedPortIsNamed(ctx, t, m, topic, root)
	})

	// Stop: the VM stops and snapshots, the working disk is gone from the host,
	// the volume disk stays.
	managedDockerPhase(t, ctx, "stop", func() {
		if err := m.ReclaimDockerWorking(ctx, topic, 1); err != nil {
			t.Fatalf("stop: %v", err)
		}
	})
	if state, err := m.State(ctx, topic, 1); err != nil || state != StateArchived {
		t.Fatalf("after stop: state %s, %v", state, err)
	}
	stopped := observe()
	if stopped.Working.HostAllocatedBytes != nil || stopped.Volumes.HostAllocatedBytes == nil || stopped.Docker == nil || stopped.Docker.Health != "stopped" {
		t.Fatalf("stopped observation = %+v", stopped)
	}

	// Start: a fresh working disk, and the engine finds the volume it kept.
	observedBoot("resume after stop", func() {
		if err := m.Resume(ctx, topic, 1, boot(true), noCheckout, nil, nil, nil, nil, managedLogLevel); err != nil {
			t.Fatalf("resume after stop: %v", err)
		}
	})
	if got := root("docker volume inspect --format '{{index .Labels \"proof\"}}' proof; cat " + DockerVolumesMount + "/proof/_data/file; docker images -q | wc -l"); got != "kept\nsurvives\n0" {
		t.Fatalf("after start = %q", got)
	}

	// Docker OFF, applied by a restart: no engine, no socket, both disks kept.
	managedDockerPhase(t, ctx, "stop for off", func() {
		if err := m.Archive(ctx, topic, 1); err != nil {
			t.Fatalf("stop for off: %v", err)
		}
	})
	observedBoot("resume off", func() {
		if err := m.Resume(ctx, topic, 1, boot(false), noCheckout, nil, nil, nil, nil, managedLogLevel); err != nil {
			t.Fatalf("resume off: %v", err)
		}
	})
	if got := root("test ! -S /run/docker.sock; systemctl is-enabled docker.service || true; test ! -d " + DockerWorkingMount + "/docker"); got != "masked" {
		t.Fatalf("off boot = %q", got)
	}
	off := observe()
	if off.Docker == nil || off.Docker.Health != "off" || off.Working.HostAllocatedBytes == nil || off.Volumes.HostAllocatedBytes == nil {
		t.Fatalf("off observation = %+v", off)
	}

	// ON again: the same disks come back, and the volume with them.
	managedDockerPhase(t, ctx, "stop for on", func() {
		if err := m.Archive(ctx, topic, 1); err != nil {
			t.Fatalf("stop for on: %v", err)
		}
	})
	observedBoot("resume on", func() {
		if err := m.Resume(ctx, topic, 1, boot(true), noCheckout, nil, nil, nil, nil, managedLogLevel); err != nil {
			t.Fatalf("resume on: %v", err)
		}
	})
	if got := root("docker volume ls -q; cat " + DockerVolumesMount + "/proof/_data/file"); got != "proof\nsurvives" {
		t.Fatalf("after off/on = %q", got)
	}

	// A force stop is recorded as unclean and deletes nothing.
	managedDockerPhase(t, ctx, "force stop", func() {
		if err := m.ForceStop(ctx, topic, 1); err != nil {
			t.Fatalf("force stop: %v", err)
		}
	})
	forced := observe()
	if !forced.UncleanShutdown || forced.Working.HostAllocatedBytes == nil || forced.Volumes.HostAllocatedBytes == nil {
		t.Fatalf("forced observation = %+v", forced)
	}

	// The boot after a force stop: whatever journal the kill left unreplayed is
	// repaired into a fresh artifact before anything attaches it, so the engine
	// comes back ready on the same retained volume store.
	observedBoot("resume after force stop", func() {
		if err := m.Resume(ctx, topic, 1, boot(true), noCheckout, nil, nil, nil, nil, managedLogLevel); err != nil {
			t.Fatalf("resume after force stop: %v", err)
		}
	})
	if got := root("docker volume ls -q; cat " + DockerVolumesMount + "/proof/_data/file"); got != "proof\nsurvives" {
		t.Fatalf("after a force stop = %q", got)
	}
	if got := observe(); got.Docker == nil || got.Docker.Health != "ready" {
		t.Fatalf("observation after recovery = %+v", got)
	}
	managedDockerPhase(t, ctx, "stop for purge", func() {
		if err := m.Archive(ctx, topic, 1); err != nil {
			t.Fatalf("stop for purge: %v", err)
		}
	})

	// A confirmed purge: both disks gone, the VM left stopped; the next
	// enabled boot provisions empty disks under the new volume incarnation.
	managedDockerPhase(t, ctx, "purge", func() {
		if err := m.PurgeDockerData(ctx, topic, 1); err != nil {
			t.Fatalf("purge: %v", err)
		}
	})
	if state, err := m.State(ctx, topic, 1); err != nil || state != StateArchived {
		t.Fatalf("after purge: state %s, %v", state, err)
	}
	purged := observe()
	if purged.Working.HostAllocatedBytes != nil || purged.Volumes.HostAllocatedBytes != nil {
		t.Fatalf("purged observation = %+v", purged)
	}
	command.VolumeIdentity, command.VolumeIncarnation = protocol.DockerVolumeResourceIdentity(topic, 2), 2
	observedBoot("resume after purge", func() {
		if err := m.Resume(ctx, topic, 1, boot(true), noCheckout, nil, nil, nil, nil, managedLogLevel); err != nil {
			t.Fatalf("resume after purge: %v", err)
		}
	})
	if got := root("docker volume ls -q | wc -l"); got != "0" {
		t.Fatalf("after purge the volume store still holds %s volumes", got)
	}
	// Every enabled boot tells hubd what it is about to expose: the first boot,
	// the start, the ON after OFF, the boot after the force stop and the boot
	// after the purge. The OFF boot exposes nothing and says nothing. The last
	// one names the new incarnation.
	if len(prepared) != 5 || prepared[4].Volumes.Identity != command.VolumeIdentity || prepared[3].Volumes.Identity == command.VolumeIdentity {
		t.Fatalf("hub acknowledgments = %+v", prepared)
	}
}

// loadListenerImage builds a real HTTP listener into a scratch image and loads
// it into the guest's Docker engine. The port proof needs no public registry;
// the separate registry test exercises pulls and their credentials.
func loadListenerImage(ctx context.Context, t *testing.T, sb *microsandbox.Sandbox, root func(string) string) string {
	t.Helper()

	dir, err := os.MkdirTemp(t.TempDir(), "listener-")
	if err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, "listener"), "./testdata/listener")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the container listener: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\nCOPY listener /listener\nENTRYPOINT [\"/listener\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := "distributed-listener:" + filepath.Base(dir)
	image := exec.CommandContext(ctx, "docker", "build", "--network=none", "--platform", "linux/"+runtime.GOARCH, "--tag", ref, dir)
	if out, err := image.CombinedOutput(); err != nil {
		t.Fatalf("building the listener image: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		// Test cleanup runs after cancellation; retain caller values and bound removal.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		remove := exec.CommandContext(cleanupCtx, "docker", "image", "rm", ref)
		if out, err := remove.CombinedOutput(); err != nil {
			t.Errorf("removing the host listener image: %v\n%s", err, out)
		}
	})
	archive := filepath.Join(dir, "listener.tar")
	save := exec.CommandContext(ctx, "docker", "image", "save", "--output", archive, ref)
	if out, err := save.CombinedOutput(); err != nil {
		t.Fatalf("saving the listener image: %v\n%s", err, out)
	}
	guestArchive := root("mktemp --suffix=.tar")
	if err := sb.FS().CopyFromHost(ctx, archive, guestArchive); err != nil {
		t.Fatalf("copying the listener image into the guest: %v", err)
	}
	root("docker load --input " + guestArchive + " && rm " + guestArchive)
	return ref
}

// publishedPortIsNamed runs a container with a published port and reads the
// guest the way the node does, with the layer's own `stats` verb: as root the
// docker-proxy holding the published port is there and names the container's
// compose service; as the image's user it is invisible, which is why the node
// reads as root.
func publishedPortIsNamed(ctx context.Context, t *testing.T, m *Manager, topic string, root func(string) string) {
	t.Helper()
	const published = 18085
	sb, err := m.Sandbox(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	image := loadListenerImage(ctx, t, sb, root)
	const listenerPort = 1025
	root("docker run --pull=never -d --name listening-proof --label com.docker.compose.service=mail -p " +
		strconv.Itoa(published) + ":" + strconv.Itoa(listenerPort) + " " + image + " -listen :" + strconv.Itoa(listenerPort) + " >/dev/null")
	shell := NewShell(sb)
	read := func(run func(context.Context, string, string, map[string]string) (string, string, int, error)) stats.Snapshot {
		t.Helper()
		stdout, stderr, exit, err := run(ctx, LayerBinary+" stats", "/", nil)
		if err != nil || exit != 0 {
			t.Fatalf("stats in the guest: exit %d, %v: %s", exit, err, stderr)
		}
		var snap stats.Snapshot
		if err := json.Unmarshal([]byte(stdout), &snap); err != nil {
			t.Fatalf("the guest's snapshot: %v", err)
		}
		return snap
	}

	asRoot := read(shell.RunAsRoot)
	commands := map[int]string{}
	for _, one := range asRoot.Processes {
		commands[one.PID] = one.Command
	}
	named := 0
	for _, port := range asRoot.Ports {
		if port.Port != published {
			continue
		}
		if argv := strings.Fields(commands[port.PID]); len(argv) == 0 || path.Base(argv[0]) != "docker-proxy" {
			t.Errorf("port %d is held by %q, want docker-proxy", published, commands[port.PID])
		}
		if port.Container != "mail" {
			t.Errorf("the published port's row = %+v, want container mail", port)
		}
		named++
	}
	if named == 0 {
		t.Fatalf("the root reading does not carry the published port %d: %+v", published, asRoot.Ports)
	}

	for _, port := range read(shell.Run).Ports {
		if port.Port == published {
			t.Errorf("the image's user sees the root-owned docker-proxy listener: %+v", port)
		}
	}
}
