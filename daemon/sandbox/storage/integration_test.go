package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// damage raises a real file's link count in the image's inode, which
// `e2fsck -f -n` reports and refuses to correct and `e2fsck -f -p` corrects.
func damage(t *testing.T, path, file string) {
	t.Helper()
	if err := tool(t.Context(), "debugfs", "-w", "-R", "sif "+file+" links_count 5", path); err != nil {
		t.Fatal(err)
	}
	if err := tool(t.Context(), "e2fsck", "-f", "-n", path); err == nil {
		t.Fatal("damaged image still passes offline verification")
	}
}

func writeFile(t *testing.T, image, name, content string) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "payload")
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tool(t.Context(), "debugfs", "-w", "-R", "write "+source+" "+name, image); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, image, name string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "dump")
	if err := tool(t.Context(), "debugfs", "-R", "dump "+name+" "+out, image); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

// interruptedRepair proves the original artifact is still on disk while the
// candidate is being repaired, then fails the publication.
type interruptedRepair struct {
	E2FS
	t         *testing.T
	candidate *string
}

func (b interruptedRepair) RepairCopy(ctx context.Context, source, target string) error {
	*b.candidate = target
	if err := b.E2FS.RepairCopy(ctx, source, target); err != nil {
		return err
	}
	if _, err := os.Stat(source); err != nil {
		b.t.Errorf("original artifact removed before adoption: %v", err)
	}
	return &os.PathError{Op: "write", Path: target, Err: unix.ENOSPC}
}

// plainBackend implements only Backend — no RepairCopy — so detached recovery
// must be refused rather than attempted destructively on the retained artifact.
type plainBackend struct{ e E2FS }

func (b plainBackend) Create(ctx context.Context, path string, capacity int64, layout []string) error {
	return b.e.Create(ctx, path, capacity, layout)
}

func (b plainBackend) Inspect(ctx context.Context, path string) (Filesystem, error) {
	return b.e.Inspect(ctx, path)
}

func (b plainBackend) GrowCopy(ctx context.Context, source, target string, capacity int64) error {
	return b.e.GrowCopy(ctx, source, target, capacity)
}

func (b plainBackend) Clone(ctx context.Context, source *os.File, target string, capacity int64) error {
	return b.e.Clone(ctx, source, target, capacity)
}

func TestRecoveryRepairsDetachedFilesystemIntoANewArtifact(t *testing.T) {
	s, token, r := testStore(t)
	volume := pathOf(t, s, r.Volumes)
	writeFile(t, volume, "payload", "retained-docker-volume-content")
	damage(t, volume, "payload")

	if _, err := s.Ensure(t.Context(), token, Capacities{testCapacity, testCapacity}, false); err == nil {
		t.Fatal("provisioned over a corrupt retained disk")
	}
	if _, err := s.Activate(t.Context(), token); err == nil {
		t.Fatal("attached a corrupt disk")
	}

	s.backend = plainBackend{}
	if _, err := s.RecoverFilesystem(t.Context(), Stopped{token, true}, Volumes); err == nil {
		t.Fatal("backend without RepairCopy accepted recovery")
	}

	var candidate string
	s.backend = interruptedRepair{t: t, candidate: &candidate}
	if _, err := s.RecoverFilesystem(t.Context(), Stopped{token, true}, Volumes); !errors.Is(err, unix.ENOSPC) {
		t.Fatalf("failed repair was hidden: %v", err)
	}
	s.backend = E2FS{}
	// Observe cannot read this topic: the retained disk is still the damaged
	// one, so the manifest itself says what the failed repair published.
	if err := s.locked(t.Context(), func(j *journal) error {
		if got := j.Topics[token.Topic].Volumes.ID; got != r.Volumes.ID {
			t.Fatalf("failed repair published a disk: %s", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(candidate); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed repair left its candidate: %v", err)
	}
	if _, err := os.Stat(volume); err != nil {
		t.Fatalf("failed repair removed the original: %v", err)
	}
	stale := token
	stale.Nonce = opaque()
	if _, err := s.RecoverFilesystem(t.Context(), Stopped{stale, true}, Volumes); !errors.Is(err, ErrStale) {
		t.Fatalf("stale custody accepted: %v", err)
	}
	if _, err := s.RecoverFilesystem(t.Context(), Stopped{token, false}, Volumes); !errors.Is(err, ErrStopped) {
		t.Fatalf("unacknowledged stop accepted: %v", err)
	}

	recovered, err := s.RecoverFilesystem(t.Context(), Stopped{token, true}, Volumes)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Volumes.ID == r.Volumes.ID {
		t.Fatal("repair reused the damaged artifact")
	}
	if recovered.Volumes.UUID != r.Volumes.UUID || recovered.Volumes.Capacity != r.Volumes.Capacity {
		t.Fatalf("repair changed filesystem identity: %+v", recovered.Volumes)
	}
	if _, err := os.Stat(volume); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("damaged artifact retained after adoption: %v", err)
	}
	if got := readFile(t, pathOf(t, s, recovered.Volumes), "payload"); got != "retained-docker-volume-content" {
		t.Fatalf("repair lost content: %q", got)
	}
	if _, err := s.Ensure(t.Context(), token, Capacities{testCapacity, testCapacity}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Activate(t.Context(), token); err != nil {
		t.Fatal(err)
	}
}

func TestBoundMetadataIsFencedPersistedAndCopied(t *testing.T) {
	s, token, _ := testStore(t)
	settings := json.RawMessage(`{"docker":true}`)
	metadata := Metadata{
		Version:           1,
		RootSnapshot:      "snapshot-identity",
		WorkingIdentity:   "working-identity",
		VolumeIdentity:    "volume-identity",
		VolumeIncarnation: 3,
		AppliedSettings:   settings,
	}
	staleToken := token
	staleToken.Nonce = opaque()
	if err := s.BindMetadata(t.Context(), staleToken, metadata); !errors.Is(err, ErrStale) {
		t.Fatalf("stale token accepted: %v", err)
	}
	invalid := metadata
	invalid.Version = 0
	if err := s.BindMetadata(t.Context(), token, invalid); err == nil {
		t.Fatal("unversioned metadata accepted")
	}
	if err := s.BindMetadata(t.Context(), token, metadata); err != nil {
		t.Fatal(err)
	}
	// The caller's slice is its own: rewriting it must not rewrite the manifest.
	settings[2] = 'X'

	active, err := s.Activate(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindMetadata(t.Context(), active.Token, metadata); !errors.Is(err, ErrStopped) {
		t.Fatalf("rebound beneath an attached execution: %v", err)
	}
	if err := s.Release(t.Context(), Stopped{active.Token, true}); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(s.directory, Options{Inventory: s.inventory})
	if err != nil {
		t.Fatal(err)
	}
	obs, err := reopened.Observe(t.Context(), token.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Resources.Metadata == nil || obs.Resources.Metadata.VolumeIdentity != "volume-identity" || obs.Resources.Metadata.VolumeIncarnation != 3 || obs.Resources.Metadata.RootSnapshot != "snapshot-identity" {
		t.Fatalf("metadata did not survive restart: %+v", obs.Resources.Metadata)
	}
	if string(obs.Resources.Metadata.AppliedSettings) != `{"docker":true}` {
		t.Fatalf("bind kept the caller's slice: %s", obs.Resources.Metadata.AppliedSettings)
	}
	// Observation is a deep copy: rewriting it must not rewrite the manifest.
	obs.Resources.Metadata.RootSnapshot = "rewritten"
	obs.Resources.Metadata.AppliedSettings[2] = 'X'
	obs.Resources.Metadata = nil
	again, err := reopened.Observe(t.Context(), token.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if again.Resources.Metadata.RootSnapshot != "snapshot-identity" || string(again.Resources.Metadata.AppliedSettings) != `{"docker":true}` {
		t.Fatalf("observation shared the manifest's metadata: %+v", again.Resources.Metadata)
	}
}

func TestReservePersistsAndGovernsAdmission(t *testing.T) {
	s, token, _ := testStore(t)
	if err := s.CheckAdmission(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetReserve(t.Context(), -1); err == nil {
		t.Fatal("negative reserve accepted")
	}
	// Larger than any real backing filesystem, so admission must refuse.
	if err := s.SetReserve(t.Context(), 1<<62); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckAdmission(t.Context()); !errors.Is(err, ErrSpace) {
		t.Fatalf("runtime work admitted against the reserve: %v", err)
	}
	if _, err := s.Activate(t.Context(), token); !errors.Is(err, ErrSpace) {
		t.Fatalf("attachment admitted against the reserve: %v", err)
	}

	reopened, err := Open(s.directory, Options{Inventory: s.inventory})
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.CheckAdmission(t.Context()); !errors.Is(err, ErrSpace) {
		t.Fatalf("reserve did not survive restart: %v", err)
	}
	if err := reopened.SetReserve(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckAdmission(t.Context()); err != nil {
		t.Fatalf("lowered reserve not shared between handles: %v", err)
	}
	if _, err := s.Activate(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	s.inventory = func(context.Context) (Inventory, error) { return Inventory{}, nil }
	if err := s.CheckAdmission(t.Context()); !errors.Is(err, ErrInventory) {
		t.Fatalf("unknown inventory admitted: %v", err)
	}
}

// A fresh working disk carries the volume store's mount point and the
// containerd root; a fresh volumes disk is the empty store itself.
func TestFreshDisksCarryTheirLayout(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	for _, tc := range []struct {
		kind Kind
		want []string
	}{{Working, []string{"containerd", "docker"}}, {Volumes, nil}} {
		path := filepath.Join(dir, string(tc.kind)+".ext4")
		if err := (E2FS{}).Create(ctx, path, 128<<20, Layout(tc.kind)); err != nil {
			t.Fatal(err)
		}
		out, err := exec.CommandContext(ctx, "debugfs", "-R", "ls -p /", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Split(line, "/")
			if len(fields) > 5 && fields[5] != "." && fields[5] != ".." && fields[5] != "lost+found" {
				got = append(got, fields[5])
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%s disk root = %v, want %v", tc.kind, got, tc.want)
		}
		if tc.kind != Working {
			continue
		}
		out, err = exec.CommandContext(ctx, "debugfs", "-R", "ls -p /docker", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), "/volumes/") {
			t.Fatalf("working disk has no docker/volumes mount point: %s", out)
		}
	}
}
