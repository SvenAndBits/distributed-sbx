//go:build sandboxvm

package vm

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestWorkingTemplateUsesProjectIdentityAndStaleGolden(t *testing.T) {
	m, _ := fakeManager(t)
	cache, err := golden.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.UseGoldenStorage(cache)
	project := protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/api", UpstreamID: new(int64(42))}
	key, err := project.BuilderKey()
	if err != nil {
		t.Fatal(err)
	}
	build, err := cache.BeginBuild(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(build.Directory, "working.partial")
	if err := (storage.E2FS{}).Create(t.Context(), path, cleanupTestCapacity, storage.Layout(storage.Working)); err != nil {
		t.Fatal(err)
	}
	if err := cache.Install(key, path, []string{"old-image:1"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := cache.FinishBuild(*build); err != nil {
		t.Fatal(err)
	}
	// A failed newer set must not prevent cloning the installed stale disk.
	if err := cache.RecordFailure(key, []string{"new-image:2"}); err != nil {
		t.Fatal(err)
	}
	template, closeTemplate := m.workingTemplate(project, true)
	if template.Source == nil || template.Seed.GoldenID != build.ID || template.Seed.Reason != "" {
		t.Fatalf("stale template = %+v", template)
	}
	closeTemplate()
	m.UseManagedStorage(openCleanupStore(t, t.TempDir()))
	command := protocol.SandboxStorageCommand{
		WorkingIdentity: protocol.DockerWorkingResourceIdentity("seed-topic", 1),
		VolumeIdentity:  protocol.DockerVolumeResourceIdentity("seed-topic", 1), VolumeIncarnation: 1,
		Settings: protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{RootBytes: cleanupTestCapacity, WorkingBytes: cleanupTestCapacity, VolumeBytes: cleanupTestCapacity}},
	}
	acknowledged := false
	m.SetStoragePreparedHandler(func(_ context.Context, _ string, _ uint64, observation protocol.SandboxStorageObservation) error {
		if observation.WorkingSeed == nil || observation.WorkingSeed.GoldenID != build.ID {
			t.Fatalf("prepared acknowledgment lost seed: %+v", observation.WorkingSeed)
		}
		acknowledged = true
		return nil
	})
	options, err := m.managedBootOptions(t.Context(), "seed-topic", 1, 1, command, "", project)
	if err != nil || len(options) != 1 || !acknowledged {
		t.Fatalf("fresh boot options = %d, acknowledged = %v: %v", len(options), acknowledged, err)
	}
	measured, err := m.storage.Observe(t.Context(), "seed-topic")
	if err != nil || measured.Working == nil || measured.Working.Artifact.Seed == nil || measured.Working.Artifact.Seed.GoldenID != build.ID {
		t.Fatalf("active disk lost seed: %+v: %v", measured.Working, err)
	}
	retained, closeRetained := m.workingTemplate(project, false)
	closeRetained()
	if retained.Source != nil {
		t.Fatal("looked up a golden for an existing working disk")
	}
	project.UpstreamID = new(int64(99))
	absent, closeAbsent := m.workingTemplate(project, true)
	closeAbsent()
	if absent.Source != nil || absent.Seed.Reason == "" {
		t.Fatalf("another project's template = %+v", absent)
	}
	project.UpstreamID = new(int64(42))
	installed := filepath.Join(filepath.Dir(build.Directory), build.ID+".ext4")
	if err := os.Remove(installed); err != nil {
		t.Fatal(err)
	}
	broken, closeBroken := m.workingTemplate(project, true)
	closeBroken()
	if broken.Source != nil || !strings.Contains(broken.Seed.Reason, "read golden disk") {
		t.Fatalf("cache error was not reported: %+v", broken)
	}
}

func TestPreparedObservationCarriesWorkingSeed(t *testing.T) {
	for _, seed := range []*storage.WorkingSeed{nil, {GoldenID: "installed-golden"}, {Reason: "golden disk unavailable"}} {
		measured := storage.Observation{Working: &storage.DiskObservation{Artifact: storage.Artifact{Seed: seed}}}
		observation := preparedObservation("topic", 1, protocol.SandboxStorageCommand{}, measured)
		var want *protocol.SandboxWorkingSeed
		if seed != nil {
			want = &protocol.SandboxWorkingSeed{GoldenID: seed.GoldenID, Reason: seed.Reason}
		}
		if !reflect.DeepEqual(observation.WorkingSeed, want) {
			t.Fatalf("working seed = %+v, want %+v", observation.WorkingSeed, want)
		}
		if got := workingSeedObservation(nil); got != nil {
			t.Fatalf("reclaimed disk seed = %+v", got)
		}
	}
}
