//go:build sandboxvm

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const cleanupTestCapacity int64 = 32 << 20

// These tests run production cleanup and Store/E2FS against real ext4 images.
// Only the runtime boundary is fake: no guest boots, and its ledger/fault hook
// makes failed stops and custody changes deterministic. Runtime detach is proved
// separately by the booting managed-storage test.
type cleanupFixture struct {
	m         *Manager
	rt        *fakeRuntime
	s         *storage.Store
	dir       string
	token     storage.Token
	resources storage.Resources
}

func openCleanupStore(t *testing.T, dir string) *storage.Store {
	t.Helper()
	zero := int64(0)
	s, err := storage.Open(dir, storage.Options{ReserveBytes: &zero, Backend: storage.E2FS{}, Inventory: func(context.Context) (storage.Inventory, error) { return storage.Inventory{Known: true}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newCleanupFixture(t *testing.T, generation, incarnation uint64, disks, metadata bool) *cleanupFixture {
	t.Helper()
	m, rt := fakeManager(t)
	dir := t.TempDir()
	s := openCleanupStore(t, dir)
	m.storage = s
	token, err := s.Claim(t.Context(), "cleanup-topic", generation, 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &cleanupFixture{m: m, rt: rt, s: s, dir: dir, token: token}
	if disks {
		f.resources, err = s.Ensure(t.Context(), token, storage.Capacities{Working: cleanupTestCapacity, Volumes: cleanupTestCapacity}, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range []*storage.Artifact{f.resources.Working, f.resources.Volumes} {
			path := f.path(t, a)
			payload := filepath.Join(t.TempDir(), "payload")
			if err := os.WriteFile(payload, []byte(a.ID), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, command := range []string{"mkdir anonymous-id", "mkdir anonymous-id/_data", "write " + payload + " metadata.db", "write " + payload + " anonymous-id/opts.json", "write " + payload + " anonymous-id/_data/value"} {
				cleanupDebugfs(t, path, "-w", "-R", command)
			}
		}
	}
	if metadata {
		if err := s.BindMetadata(t.Context(), token, storage.Metadata{Version: 1, WorkingIdentity: protocol.DockerWorkingResourceIdentity(token.Topic, generation), VolumeIdentity: protocol.DockerVolumeResourceIdentity(token.Topic, incarnation), VolumeIncarnation: incarnation, AppliedSettings: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	f.resources = f.observe(t)
	f.assertDisks(t, disks, disks)
	return f
}

func cleanupDebugfs(t *testing.T, path string, args ...string) {
	t.Helper()
	args = append(args, path)
	if out, err := exec.CommandContext(t.Context(), "debugfs", args...).CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v: %s", err, out)
	}
}

func (f *cleanupFixture) path(t *testing.T, a *storage.Artifact) string {
	t.Helper()
	p, err := f.s.Path(*a)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *cleanupFixture) observe(t *testing.T) storage.Resources {
	t.Helper()
	obs, err := f.s.Observe(t.Context(), f.token.Topic)
	if err != nil {
		t.Fatal(err)
	}
	return obs.Resources
}

func (f *cleanupFixture) assertDisks(t *testing.T, working, volumes bool) {
	t.Helper()
	r := f.observe(t)
	if r.Token != f.token {
		t.Fatalf("cleanup changed custody: %+v, want %+v", r.Token, f.token)
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Topics  map[string]storage.Resources
		Pending []storage.Artifact
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(manifest.Topics[f.token.Topic], r) || len(manifest.Pending) != 0 {
		t.Fatalf("manifest does not match observed custody: %s", data)
	}
	if !reflect.DeepEqual(r.Metadata, f.resources.Metadata) {
		t.Fatal("cleanup rewrote ownership metadata")
	}
	for i, want := range []bool{working, volumes} {
		got := []*storage.Artifact{r.Working, r.Volumes}[i]
		original := []*storage.Artifact{f.resources.Working, f.resources.Volumes}[i]
		if (got != nil) != want {
			t.Fatalf("disk %d present=%v, want %v", i, got != nil, want)
		}
		if original == nil {
			continue
		}
		path := f.path(t, original)
		_, err := os.Stat(path)
		if !want {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("deleted disk still exists: %s: %v", path, err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, original) {
			t.Fatalf("retained artifact changed: %+v / %+v: %v", got, original, err)
		}
		for _, name := range []string{"metadata.db", "anonymous-id/opts.json", "anonymous-id/_data/value"} {
			out := filepath.Join(t.TempDir(), "dump")
			cleanupDebugfs(t, path, "-R", "dump "+name+" "+out)
			value, err := os.ReadFile(out)
			if err != nil || string(value) != original.ID {
				t.Fatalf("lost %s in %s: %q: %v", name, path, value, err)
			}
		}
	}
}

func assertCleanupResult(t *testing.T, got protocol.CleanupResult, outcome protocol.CleanupOutcome, ids []string) {
	t.Helper()
	if got.Outcome != outcome {
		t.Fatalf("cleanup=%+v, want %s", got, outcome)
	}
	if outcome == protocol.CleanupFailed {
		if got.Code != "docker-storage" || got.Message == "" || !slices.Equal(got.Leftovers, ids) {
			t.Fatalf("incomplete failure: %+v", got)
		}
	} else if got.Code != "" || got.Message != "" || len(got.Leftovers) != 0 {
		t.Fatalf("unexpected failure detail: %+v", got)
	}
}

func (f *cleanupFixture) ids(generations ...uint64) ([]string, []string) {
	w := make([]string, len(generations))
	for i, g := range generations {
		w[i] = protocol.DockerWorkingResourceIdentity(f.token.Topic, g)
	}
	incarnation := uint64(1)
	if f.resources.Metadata != nil {
		incarnation = f.resources.Metadata.VolumeIncarnation
	}
	return w, []string{protocol.DockerVolumeResourceIdentity(f.token.Topic, incarnation)}
}

func TestManagedCleanupGenerationFence(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		generation, fence, incarnation uint64
		generations                    []uint64
	}{
		{"node8.3-retained-generation-one", 1, 3, 1, []uint64{1, 2, 3}},
		{"same-generation", 1, 1, 1, []uint64{1}},
		{"extra-older-working-identities", 3, 3, 1, []uint64{1, 2, 3}},
		{"volume-incarnation-exceeds-fence", 1, 1, 7, []uint64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCleanupFixture(t, tc.generation, tc.incarnation, true, true)
			w, v := f.ids(tc.generations...)
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, tc.fence, w, v)
			assertCleanupResult(t, a, protocol.CleanupRemoved, w)
			assertCleanupResult(t, b, protocol.CleanupRemoved, v)
			name, err := SandboxName(f.token.Topic, tc.generation)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.rt.ledger(), []string{"GetSandbox " + name}) {
				t.Fatalf("did not stop observed generation: %v", f.rt.ledger())
			}
			f.assertDisks(t, false, false)
			f.s = openCleanupStore(t, f.dir)
			f.m.storage = f.s
			a, b = f.m.CleanupDockerStorage(t.Context(), f.token.Topic, tc.fence, w, v)
			assertCleanupResult(t, a, protocol.CleanupAbsent, w)
			assertCleanupResult(t, b, protocol.CleanupAbsent, v)
			f.assertDisks(t, false, false)
		})
	}
}

func TestManagedCleanupClaimBeforeEnsure(t *testing.T) {
	f := newCleanupFixture(t, 1, 1, false, false)
	w, v := f.ids(1)
	a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 1, w, v)
	assertCleanupResult(t, a, protocol.CleanupAbsent, w)
	assertCleanupResult(t, b, protocol.CleanupAbsent, v)
	if len(f.rt.ledger()) != 1 {
		t.Fatalf("claimed record was not stopped: %v", f.rt.ledger())
	}
	f.assertDisks(t, false, false)
}

func TestManagedCleanupMissingArtifact(t *testing.T) {
	for _, kind := range []storage.Kind{storage.Working, storage.Volumes} {
		t.Run(string(kind), func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, true)
			artifact := f.resources.Working
			if kind == storage.Volumes {
				artifact = f.resources.Volumes
			}
			if err := f.s.DeleteExact(t.Context(), storage.Stopped{Token: f.token, Acknowledged: true}, kind, artifact.ID); err != nil {
				t.Fatal(err)
			}
			f.s = openCleanupStore(t, f.dir)
			f.m.storage = f.s
			w, v := f.ids(1, 2, 3)
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
			wa, wb := protocol.CleanupAbsent, protocol.CleanupRemoved
			if kind == storage.Volumes {
				wa, wb = wb, wa
			}
			assertCleanupResult(t, a, wa, w)
			assertCleanupResult(t, b, wb, v)
			f.assertDisks(t, false, false)
		})
	}
}

func TestManagedCleanupMissingMetadataWithOneArtifact(t *testing.T) {
	for _, removed := range []storage.Kind{storage.Working, storage.Volumes} {
		t.Run(string(removed), func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, false)
			artifact := f.resources.Working
			if removed == storage.Volumes {
				artifact = f.resources.Volumes
			}
			if err := f.s.DeleteExact(t.Context(), storage.Stopped{Token: f.token, Acknowledged: true}, removed, artifact.ID); err != nil {
				t.Fatal(err)
			}
			w, v := f.ids(1, 2, 3)
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
			wa, wb := protocol.CleanupAbsent, protocol.CleanupFailed
			if removed == storage.Volumes {
				wa, wb = wb, wa
			}
			assertCleanupResult(t, a, wa, w)
			assertCleanupResult(t, b, wb, v)
			f.assertDisks(t, removed != storage.Working, removed != storage.Volumes)
		})
	}
}

func TestManagedCleanupMissingPhysicalArtifactFailsClosed(t *testing.T) {
	for _, missing := range []storage.Kind{storage.Working, storage.Volumes} {
		t.Run(string(missing), func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, true)
			before, err := os.ReadFile(filepath.Join(f.dir, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			artifact, retained := f.resources.Working, f.resources.Volumes
			if missing == storage.Volumes {
				artifact, retained = retained, artifact
			}
			if err := os.Remove(f.path(t, artifact)); err != nil {
				t.Fatal(err)
			}
			w, v := f.ids(1, 2, 3)
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
			assertCleanupResult(t, a, protocol.CleanupFailed, w)
			assertCleanupResult(t, b, protocol.CleanupFailed, v)
			after, err := os.ReadFile(filepath.Join(f.dir, "manifest.json"))
			if err != nil || string(before) != string(after) {
				t.Fatalf("corrupt inventory changed: %v", err)
			}
			if len(f.rt.ledger()) != 0 {
				t.Fatal("stopped runtime after corrupt inventory")
			}
			for _, name := range []string{"metadata.db", "anonymous-id/opts.json", "anonymous-id/_data/value"} {
				out := filepath.Join(t.TempDir(), "dump")
				cleanupDebugfs(t, f.path(t, retained), "-R", "dump "+name+" "+out)
				value, err := os.ReadFile(out)
				if err != nil || string(value) != retained.ID {
					t.Fatalf("lost retained data %s: %q: %v", name, value, err)
				}
			}
		})
	}
}

func TestManagedCleanupEmptyCategoriesRetainArtifacts(t *testing.T) {
	for _, both := range []bool{false, true} {
		t.Run(map[bool]string{false: "working-omitted", true: "both-omitted"}[both], func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, true)
			_, v := f.ids(1)
			wantVolume := protocol.CleanupRemoved
			if both {
				v, wantVolume = nil, protocol.CleanupAbsent
			}
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, nil, v)
			assertCleanupResult(t, a, protocol.CleanupAbsent, nil)
			assertCleanupResult(t, b, wantVolume, v)
			f.assertDisks(t, true, both)
			if both && len(f.rt.ledger()) != 0 {
				t.Fatal("empty request stopped runtime")
			}
		})
	}
}

func TestManagedCleanupPartialRetryAndOmittedVolumes(t *testing.T) {
	for _, omitted := range []bool{false, true} {
		t.Run(map[bool]string{false: "unlisted-volume", true: "omitted-volume-recreate"}[omitted], func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, true)
			w, ownedVolume := f.ids(1)
			v := []string{protocol.DockerVolumeResourceIdentity(f.token.Topic, 2)}
			want := protocol.CleanupFailed
			if omitted {
				v, want = nil, protocol.CleanupAbsent
			}
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 1, w, v)
			assertCleanupResult(t, a, protocol.CleanupRemoved, w)
			assertCleanupResult(t, b, want, v)
			f.assertDisks(t, false, true)
			f.s = openCleanupStore(t, f.dir)
			f.m.storage = f.s
			if omitted {
				// Recreate changes the working generation while the complete volume
				// artifact, anonymous identities and metadata remain intact.
				next, err := f.s.Claim(t.Context(), f.token.Topic, 2, 23, &storage.Stopped{Token: f.token, Acknowledged: true})
				if err != nil {
					t.Fatal(err)
				}
				fresh, err := f.s.Ensure(t.Context(), next, storage.Capacities{Working: cleanupTestCapacity, Volumes: cleanupTestCapacity}, false)
				if err != nil {
					t.Fatal(err)
				}
				if fresh.Volumes.ID != f.resources.Volumes.ID || fresh.Working.ID == f.resources.Working.ID {
					t.Fatal("recreate did not preserve volume identity")
				}
				if err := f.s.ReclaimWorking(t.Context(), storage.Stopped{Token: next, Acknowledged: true}); err != nil {
					t.Fatal(err)
				}
				f.token = next
				f.assertDisks(t, false, true)
			}
			a, b = f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 2, w, ownedVolume)
			assertCleanupResult(t, a, protocol.CleanupAbsent, w)
			assertCleanupResult(t, b, protocol.CleanupRemoved, ownedVolume)
			f.assertDisks(t, false, false)
		})
	}
}

func TestManagedCleanupUnlistedWorkingRetained(t *testing.T) {
	f := newCleanupFixture(t, 1, 1, true, true)
	w, v := f.ids(2, 3)
	a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
	assertCleanupResult(t, a, protocol.CleanupFailed, w)
	assertCleanupResult(t, b, protocol.CleanupRemoved, v)
	f.assertDisks(t, true, false)
}

func TestManagedCleanupNewerCustody(t *testing.T) {
	f := newCleanupFixture(t, 4, 1, true, true)
	w, v := f.ids(1, 2, 3)
	a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
	assertCleanupResult(t, a, protocol.CleanupFailed, w)
	assertCleanupResult(t, b, protocol.CleanupFailed, v)
	if len(f.rt.ledger()) != 0 {
		t.Fatalf("stopped newer custody: %v", f.rt.ledger())
	}
	f.assertDisks(t, true, true)
}

func TestManagedCleanupValidationEvenAbsent(t *testing.T) {
	for _, present := range []bool{false, true} {
		for _, kind := range []storage.Kind{storage.Working, storage.Volumes} {
			for _, suffix := range []string{"cross-topic", "zero", "leading-zero", "missing-suffix", "overflow", "negative", "trailing-junk", "out-of-fence"} {
				if kind == storage.Volumes && suffix == "out-of-fence" {
					continue
				}
				t.Run(string(kind)+"/"+suffix+"/"+map[bool]string{false: "absent", true: "present"}[present], func(t *testing.T) {
					m, rt := fakeManager(t)
					topic := "cleanup-topic"
					m.storage = openCleanupStore(t, t.TempDir())
					var f *cleanupFixture
					if present {
						f = newCleanupFixture(t, 1, 1, true, true)
						m, rt = f.m, f.rt
					}
					w := []string{protocol.DockerWorkingResourceIdentity(topic, 1)}
					v := []string{protocol.DockerVolumeResourceIdentity(topic, 1)}
					bad := ""
					if kind == storage.Working {
						bad = map[string]string{"cross-topic": protocol.DockerWorkingResourceIdentity("other", 1), "zero": "distributed-docker-working-" + topic + "-g0", "leading-zero": "distributed-docker-working-" + topic + "-g01", "missing-suffix": "distributed-docker-working-" + topic, "overflow": "distributed-docker-working-" + topic + "-g18446744073709551616", "negative": "distributed-docker-working-" + topic + "-g-1", "trailing-junk": "distributed-docker-working-" + topic + "-g1x", "out-of-fence": protocol.DockerWorkingResourceIdentity(topic, 4)}[suffix]
						w = append(w, bad)
					} else {
						bad = map[string]string{"cross-topic": protocol.DockerVolumeResourceIdentity("other", 1), "zero": "distributed-docker-volumes-" + topic + "-v0", "leading-zero": "distributed-docker-volumes-" + topic + "-v01", "missing-suffix": "distributed-docker-volumes-" + topic, "overflow": "distributed-docker-volumes-" + topic + "-v18446744073709551616", "negative": "distributed-docker-volumes-" + topic + "-v-1", "trailing-junk": "distributed-docker-volumes-" + topic + "-v1x"}[suffix]
						v = append(v, bad)
					}
					a, b := m.CleanupDockerStorage(t.Context(), topic, 3, w, v)
					good := protocol.CleanupAbsent
					if present {
						good = protocol.CleanupRemoved
					}
					wa, wb := protocol.CleanupFailed, good
					if kind == storage.Volumes {
						wa, wb = wb, wa
					}
					assertCleanupResult(t, a, wa, w)
					assertCleanupResult(t, b, wb, v)
					if present {
						f.assertDisks(t, kind == storage.Working, kind == storage.Volumes)
					} else if len(rt.ledger()) != 0 {
						t.Fatal("stopped an absent record")
					}
				})
			}
		}
	}
}

func TestManagedCleanupMissingOrInvalidMetadata(t *testing.T) {
	for _, invalid := range []string{"missing", "working-topic", "working-generation", "volume-topic", "volume-incarnation"} {
		t.Run(invalid, func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, invalid != "missing")
			wa, wb := protocol.CleanupFailed, protocol.CleanupFailed
			if invalid != "missing" {
				metadata := *f.resources.Metadata
				switch invalid {
				case "working-topic":
					metadata.WorkingIdentity = protocol.DockerWorkingResourceIdentity("other", 1)
					wb = protocol.CleanupRemoved
				case "working-generation":
					metadata.WorkingIdentity = protocol.DockerWorkingResourceIdentity(f.token.Topic, 2)
					wb = protocol.CleanupRemoved
				case "volume-topic":
					metadata.VolumeIdentity = protocol.DockerVolumeResourceIdentity("other", 1)
					wa = protocol.CleanupRemoved
				case "volume-incarnation":
					metadata.VolumeIncarnation = 2
					wa = protocol.CleanupRemoved
				}
				if err := f.s.BindMetadata(t.Context(), f.token, metadata); err != nil {
					t.Fatal(err)
				}
				f.resources.Metadata = &metadata
			}
			w := []string{protocol.DockerWorkingResourceIdentity(f.token.Topic, 1)}
			v := []string{protocol.DockerVolumeResourceIdentity(f.token.Topic, 1)}
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
			assertCleanupResult(t, a, wa, w)
			assertCleanupResult(t, b, wb, v)
			f.assertDisks(t, wa == protocol.CleanupFailed, wb == protocol.CleanupFailed)
		})
	}
}

func TestManagedCleanupRejectedOwnershipPreservesActiveCustody(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "unlisted-identities", true: "missing-metadata"}[missing], func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, !missing)
			active, err := f.s.Activate(t.Context(), f.token)
			if err != nil {
				t.Fatal(err)
			}
			f.token = active.Token
			name, err := SandboxName(f.token.Topic, 1)
			if err != nil {
				t.Fatal(err)
			}
			f.rt.seed(name, microsandbox.SandboxStatusRunning)
			before := f.observe(t)
			if !before.Active || before.Working == nil || before.Volumes == nil {
				t.Fatalf("active custody precondition: %+v", before)
			}
			manifestPath := filepath.Join(f.dir, "manifest.json")
			manifest, err := os.ReadFile(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			w := []string{protocol.DockerWorkingResourceIdentity(f.token.Topic, 2)}
			v := []string{protocol.DockerVolumeResourceIdentity(f.token.Topic, 2)}
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
			assertCleanupResult(t, a, protocol.CleanupFailed, w)
			assertCleanupResult(t, b, protocol.CleanupFailed, v)
			if len(f.rt.ledger()) != 0 || !reflect.DeepEqual(f.observe(t), before) {
				t.Fatalf("rejected ownership changed runtime or custody: %v", f.rt.ledger())
			}
			after, err := os.ReadFile(manifestPath)
			if err != nil || string(after) != string(manifest) {
				t.Fatalf("rejected ownership rewrote durable custody: %v", err)
			}
			f.assertDisks(t, true, true)
		})
	}
}

func TestManagedCleanupStopFailureAndStaleToken(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop-failure", true: "stale-token"}[stale], func(t *testing.T) {
			f := newCleanupFixture(t, 1, 1, true, true)
			active, err := f.s.Activate(t.Context(), f.token)
			if err != nil {
				t.Fatal(err)
			}
			f.token = active.Token
			name, err := SandboxName(f.token.Topic, 1)
			if err != nil {
				t.Fatal(err)
			}
			f.rt.seed(name, microsandbox.SandboxStatusRunning)
			if stale {
				f.rt.enter = func(call fakeCall) {
					if call.op != "handle.Stop" {
						return
					}
					next, err := f.s.Claim(t.Context(), f.token.Topic, 1, 23, &storage.Stopped{Token: f.token, Acknowledged: true})
					if err != nil {
						t.Fatal(err)
					}
					f.token = next
				}
			} else {
				f.rt.fail("handle.Stop", errors.New("stop refused"))
			}
			w, v := f.ids(1, 2, 3)
			a, b := f.m.CleanupDockerStorage(t.Context(), f.token.Topic, 3, w, v)
			assertCleanupResult(t, a, protocol.CleanupFailed, w)
			assertCleanupResult(t, b, protocol.CleanupFailed, v)
			if stale && !strings.Contains(a.Message, storage.ErrStale.Error()) {
				t.Fatalf("stale custody was not reported: %+v", a)
			}
			if !stale && !f.observe(t).Active {
				t.Fatal("failed stop released active custody")
			}
			f.assertDisks(t, true, true)
		})
	}
}
