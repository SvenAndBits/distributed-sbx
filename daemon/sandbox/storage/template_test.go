package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Inject a deterministic clone failure after a real candidate has been created.
// All creation, inspection and filesystem operations still use real ext4 tools.
type failedCloneBackend struct{ E2FS }

func (e failedCloneBackend) Clone(ctx context.Context, _ *os.File, path string, capacity int64) error {
	if err := e.Create(ctx, path, capacity, Layout(Working)); err != nil {
		return err
	}
	return errors.New("injected clone failure")
}

func TestEnsureFromTemplatePersistsSeedAndRetainsVolumes(t *testing.T) {
	const goldenID = "project-golden"
	marker := `{"id":"project-golden","refs":["postgres:16"]}`
	sourcePath := filepath.Join(t.TempDir(), "golden.ext4")
	if err := (E2FS{}).Create(t.Context(), sourcePath, testCapacity, Layout(Working)); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(t.TempDir(), "golden.json")
	if err := os.WriteFile(markerPath, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tool(t.Context(), "debugfs", "-w", "-R", "write "+markerPath+" golden.json", sourcePath); err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := source.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{"seeded", "absent", "oversized", "clone-failed"} {
		t.Run(name, func(t *testing.T) {
			s, token, retained := testStore(t)
			if err := s.ReclaimWorking(t.Context(), Stopped{token, true}); err != nil {
				t.Fatal(err)
			}
			capacity := 2 * testCapacity
			template := Template{Source: source, Seed: WorkingSeed{GoldenID: goldenID}}
			wantReason := ""
			switch name {
			case "absent":
				template = Template{}
				wantReason = "golden disk unavailable"
			case "oversized":
				capacity = minimumCapacity
				wantReason = "exceeds working capacity"
			case "clone-failed":
				s.backend = failedCloneBackend{}
				wantReason = "injected clone failure"
			}
			r, err := s.EnsureFromTemplate(t.Context(), token, Capacities{capacity, testCapacity}, false, template)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.Volumes, retained.Volumes) || r.Volumes.Seed != nil {
				t.Fatalf("retained volumes changed: %+v", r.Volumes)
			}
			seed := r.Working.Seed
			if seed == nil || (wantReason == "" && (seed.GoldenID != goldenID || seed.Reason != "")) || (wantReason != "" && (seed.GoldenID != "" || !strings.Contains(seed.Reason, wantReason))) {
				t.Fatalf("seed = %+v, want reason %q", seed, wantReason)
			}
			out, err := exec.CommandContext(t.Context(), "debugfs", "-R", "cat golden.json", pathOf(t, s, r.Working)).CombinedOutput()
			if err != nil {
				t.Fatalf("read marker: %s: %v", out, err)
			}
			if wantReason == "" && !strings.Contains(string(out), marker) {
				t.Fatalf("seeded disk has no marker: %s", out)
			}
			if wantReason != "" && !strings.Contains(string(out), "File not found") {
				t.Fatalf("empty disk has golden marker: %s", out)
			}
			zero := int64(0)
			reopened, err := Open(s.directory, Options{ReserveBytes: &zero, Inventory: s.inventory})
			if err != nil {
				t.Fatal(err)
			}
			obs, err := reopened.Observe(t.Context(), token.Topic)
			if err != nil || obs.Working == nil || !reflect.DeepEqual(obs.Working.Artifact.Seed, seed) {
				t.Fatalf("seed after reopen = %+v: %v", obs.Working, err)
			}
			// A subsequent cache miss cannot reseed an existing working disk.
			again, err := reopened.EnsureFromTemplate(t.Context(), token, Capacities{capacity, testCapacity}, false, Template{})
			if err != nil || !reflect.DeepEqual(again.Working, r.Working) {
				t.Fatalf("existing working disk changed: %+v: %v", again.Working, err)
			}
			grown, err := reopened.Grow(t.Context(), Stopped{token, true}, Working, capacity+testCapacity)
			if err != nil || !reflect.DeepEqual(grown.Working.Seed, seed) {
				t.Fatalf("growth lost seed: %+v: %v", grown.Working, err)
			}
			dirty(t, pathOf(t, reopened, grown.Working), false)
			recovered, err := reopened.RecoverFilesystem(t.Context(), Stopped{token, true}, Working)
			if err != nil || recovered.Working == nil || !reflect.DeepEqual(recovered.Working.Seed, seed) {
				t.Fatalf("recovery lost seed: %+v: %v", recovered.Working, err)
			}
		})
	}
}

func TestTemplateCannotReplaceMissingRetainedDiskOrBypassCustody(t *testing.T) {
	s, token, r := testStore(t)
	stale := token
	stale.Operation++
	if _, err := s.EnsureFromTemplate(t.Context(), stale, Capacities{testCapacity, testCapacity}, false, Template{}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale custody: %v", err)
	}
	if err := os.Remove(pathOf(t, s, r.Volumes)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsureFromTemplate(t.Context(), token, Capacities{testCapacity, testCapacity}, false, Template{}); !errors.Is(err, ErrInventory) {
		t.Fatalf("missing retained disk: %v", err)
	}
}

func TestVersionOneJournalMigrationPreservesDisks(t *testing.T) {
	s, token, before := testStore(t)
	// The version 1 fixture predates seed metadata. Populate its ownership with
	// real ext4 identities, so migration must preserve actual disk bytes too.
	data, err := os.ReadFile("testdata/manifest-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var old journal
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	old.Topics[token.Topic] = &before
	data, err = json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.directory, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.directory, Options{Inventory: s.inventory})
	if err != nil {
		t.Fatal(err)
	}
	obs, err := reopened.Observe(t.Context(), token.Topic)
	if err != nil || !reflect.DeepEqual(obs.Resources, before) {
		t.Fatalf("migration changed custody: %+v: %v", obs.Resources, err)
	}
	j, err := reopened.load()
	if err != nil || j.Version != manifestVersion {
		t.Fatalf("persisted journal = %+v: %v", j, err)
	}
}
