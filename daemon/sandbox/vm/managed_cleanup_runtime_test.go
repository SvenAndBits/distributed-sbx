//go:build sandboxvm

package vm

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// These selected cases complement the nonboot matrix: the runtime must detach
// the disk attached to generation one even when deletion is fenced at three.
// Neither runtime lookup/stop nor the ext4 deletion backend is substituted.
func TestManagedCleanupRealRuntime(t *testing.T) {
	sandboxtest.Require(t)
	archive := os.Getenv(managedImageArchiveEnv)
	if archive == "" {
		t.Fatalf("%s is required; run make sandbox-docker", managedImageArchiveEnv)
	}
	m, ctx := newManager(t)
	if _, err := microsandbox.Image.Load(ctx, archive, managedImage); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	open := func() *Manager {
		t.Helper()
		manager := NewManager()
		guest, err := LocateGuestImage()
		if err != nil {
			t.Fatal(err)
		}
		manager.UseGuestImage(guest)
		manager.UseLogRoot(sandboxtest.LogRoot(t))
		manager.SetStoragePreparedHandler(func(context.Context, string, uint64, protocol.SandboxStorageObservation) error { return nil })
		if err := manager.OpenManagedStorage(ctx, directory); err != nil {
			t.Fatal(err)
		}
		return manager
	}
	m = open()
	observe := func(manager *Manager, topic string) storage.Resources {
		t.Helper()
		observation, err := manager.storage.Observe(ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		return observation.Resources
	}
	t.Run("claim-only-generation-one", func(t *testing.T) {
		const topic = "tpc_cleanup_claim"
		token, err := m.storage.Claim(ctx, topic, 1, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		a, b := open().CleanupDockerStorage(ctx, topic, 1,
			[]string{protocol.DockerWorkingResourceIdentity(topic, 1)},
			[]string{protocol.DockerVolumeResourceIdentity(topic, 1)})
		runtimeCleanupOutcome(t, a, protocol.CleanupAbsent)
		runtimeCleanupOutcome(t, b, protocol.CleanupAbsent)
		got := observe(open(), topic)
		if got.Token != token || got.Active || got.Working != nil || got.Volumes != nil || got.Metadata != nil {
			t.Fatalf("claim-only cleanup changed custody or invented disks: %+v", got)
		}
	})
	for _, tc := range []struct {
		name    string
		topic   string
		fence   uint64
		partial bool
	}{
		{"same-generation", "tpc_cleanup_same", 1, false},
		{"multigeneration-partial-reopen", "tpc_cleanup_multi", 3, true},
		{"recreate-omits-volumes", "tpc_cleanup_keep", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := open()
			topic := tc.topic
			if err := m.Delete(ctx, topic, 1); err != nil {
				t.Fatal(err)
			}
			owns(t, m, topic)
			command := protocol.SandboxStorageCommand{
				Settings:        protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{RootBytes: 6 << 30, WorkingBytes: 2 << 30, VolumeBytes: 1 << 30}},
				WorkingIdentity: protocol.DockerWorkingResourceIdentity(topic, 1),
				VolumeIdentity:  protocol.DockerVolumeResourceIdentity(topic, 7), VolumeIncarnation: 7, HostReserveBytes: 1 << 30,
			}
			cpus, memory := 2, 2048
			config := &sandbox.Config{ResolvedImage: managedImage, CPUs: &cpus, Memory: &memory, ManagedStorage: &command, ManagedStorageRevision: 1}
			if err := m.Create(ctx, topic, 1, config, noCheckout, nil, nil, nil, nil, nil, managedLogLevel); err != nil {
				t.Fatal(err)
			}
			sb, err := m.Sandbox(topic, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := managedGuestScript(ctx, sb, "docker volume create proof >/dev/null; echo retained > "+DockerVolumesMount+"/proof/_data/value"); err != nil {
				t.Fatal(err)
			}
			before := observe(m, topic)
			if !before.Active || before.Token.Generation != 1 || before.Working == nil || before.Volumes == nil {
				t.Fatalf("live disk precondition: %+v", before)
			}
			// Another topic in the same real store is an explicit retention control.
			other := topic + "-other"
			otherToken, err := m.storage.Claim(ctx, other, 1, 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.storage.Ensure(ctx, otherToken, storage.Capacities{Working: 32 << 20, Volumes: 32 << 20}, false); err != nil {
				t.Fatal(err)
			}
			otherBefore := observe(m, other)
			working := []string{command.WorkingIdentity}
			if tc.fence == 3 {
				working = append(working, protocol.DockerWorkingResourceIdentity(topic, 2), protocol.DockerWorkingResourceIdentity(topic, 3))
			}
			volumes := []string{command.VolumeIdentity}
			retain := tc.name == "recreate-omits-volumes"
			if retain {
				volumes = nil
			} else if tc.partial {
				volumes = []string{protocol.DockerVolumeResourceIdentity(topic, 8)}
			}
			reopened := open()
			if len(reopened.attached) != 0 {
				t.Fatal("reopened manager unexpectedly has an attached handle")
			}
			a, b := reopened.CleanupDockerStorage(ctx, topic, tc.fence, working, volumes)
			runtimeCleanupOutcome(t, a, protocol.CleanupRemoved)
			wantVolume := protocol.CleanupRemoved
			if retain {
				wantVolume = protocol.CleanupAbsent
			} else if tc.partial {
				wantVolume = protocol.CleanupFailed
			}
			runtimeCleanupOutcome(t, b, wantVolume)
			name, err := SandboxName(topic, 1)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := reopened.runtime.GetSandbox(ctx, name)
			if err != nil || handle.Status() != microsandbox.SandboxStatusStopped {
				t.Fatalf("observed generation one was not stopped: %v / %v", handle, err)
			}
			after := observe(open(), topic)
			if after.Active || after.Token != before.Token || after.Working != nil || !reflect.DeepEqual(after.Metadata, before.Metadata) {
				t.Fatalf("cleanup did not release exact custody: %+v", after)
			}
			if !reflect.DeepEqual(observe(open(), other), otherBefore) {
				t.Fatal("cleanup changed unrelated topic disks")
			}
			if retain || tc.partial {
				if !reflect.DeepEqual(after.Volumes, before.Volumes) {
					t.Fatal("cleanup changed retained volume artifact")
				}
			}
			if tc.partial {
				a, b = open().CleanupDockerStorage(ctx, topic, tc.fence, working, []string{command.VolumeIdentity})
				runtimeCleanupOutcome(t, a, protocol.CleanupAbsent)
				runtimeCleanupOutcome(t, b, protocol.CleanupRemoved)
			}
			if retain {
				// Recreate deletes the old root, then provisions a fresh working
				// disk with the same retained volume incarnation.
				if err := m.Delete(ctx, topic, 1); err != nil {
					t.Fatal(err)
				}
				command.WorkingIdentity = protocol.DockerWorkingResourceIdentity(topic, 2)
				command.VolumeExpected = true
				config.ManagedStorageRevision = 2
				t.Cleanup(func() {
					cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
					defer cancel()
					if err := m.Delete(cleanup, topic, 2); err != nil {
						t.Error(err)
					}
				})
				if err := m.Create(ctx, topic, 2, config, noCheckout, nil, nil, nil, nil, nil, managedLogLevel); err != nil {
					t.Fatal(err)
				}
				sb, err := m.Sandbox(topic, 2)
				if err != nil {
					t.Fatal(err)
				}
				out, err := managedGuestScript(ctx, sb, "test \"$(cat "+DockerVolumesMount+"/proof/_data/value)\" = retained && docker volume inspect proof >/dev/null")
				if err != nil {
					t.Fatalf("recreate lost volume data: %s: %v", out, err)
				}
			} else {
				a, b = open().CleanupDockerStorage(ctx, topic, tc.fence, working, []string{command.VolumeIdentity})
				runtimeCleanupOutcome(t, a, protocol.CleanupAbsent)
				runtimeCleanupOutcome(t, b, protocol.CleanupAbsent)
				if got := observe(open(), topic); got.Working != nil || got.Volumes != nil {
					t.Fatalf("retry left physical artifacts: %+v", got)
				}
			}
		})
	}
}

func runtimeCleanupOutcome(t *testing.T, result protocol.CleanupResult, want protocol.CleanupOutcome) {
	t.Helper()
	if result.Outcome != want {
		t.Fatalf("cleanup = %+v, want %s", result, want)
	}
}
