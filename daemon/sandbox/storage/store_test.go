package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

const testCapacity int64 = 32 << 20

func testStore(t *testing.T) (*Store, Token, Resources) {
	t.Helper()
	zero := int64(0)
	s, err := Open(t.TempDir(), Options{ReserveBytes: &zero, Inventory: func(context.Context) (Inventory, error) { return Inventory{Known: true}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Claim(t.Context(), "topic/opaque", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Ensure(t.Context(), token, Capacities{testCapacity, testCapacity}, false)
	if err != nil {
		t.Fatal(err)
	}
	return s, token, r
}

func pathOf(t *testing.T, s *Store, a *Artifact) string {
	t.Helper()
	p, err := s.Path(*a)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRetainedStoreSurvivesExecutionAndGrowth(t *testing.T) {
	s, token, r := testStore(t)
	volume := pathOf(t, s, r.Volumes)
	data := filepath.Join(t.TempDir(), "metadata")
	if err := os.WriteFile(data, []byte("anonymous-volume-identity-and-metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	// debugfs writes the same ext4 image the backend later copies, including
	// metadata.db and a local-driver options file outside a volume's _data.
	for _, cmd := range []string{"mkdir anonymous-id", "mkdir anonymous-id/_data", "write " + data + " metadata.db", "write " + data + " anonymous-id/opts.json", "write " + data + " anonymous-id/_data/value"} {
		if err := tool(t.Context(), "debugfs", "-w", "-R", cmd, volume); err != nil {
			t.Fatal(err)
		}
	}
	active, err := s.Activate(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Purge(t.Context(), Stopped{token, true}); !errors.Is(err, ErrStale) {
		t.Fatalf("old stop proof: %v", err)
	}
	token = active.Token
	obs, err := s.Observe(t.Context(), token.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Volumes.Filesystem != nil {
		t.Fatal("inspected attached filesystem")
	}
	if err := s.ReclaimWorking(t.Context(), Stopped{token, false}); !errors.Is(err, ErrStopped) {
		t.Fatalf("unacknowledged stop: %v", err)
	}
	if err := s.ReclaimWorking(t.Context(), Stopped{token, true}); err != nil {
		t.Fatal(err)
	}
	next, err := s.Claim(t.Context(), token.Topic, 2, 2, &Stopped{token, true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Purge(t.Context(), Stopped{token, true}); !errors.Is(err, ErrStale) {
		t.Fatalf("old custody: %v", err)
	}
	fresh, err := s.Ensure(t.Context(), next, Capacities{testCapacity, testCapacity}, false)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Volumes.ID != r.Volumes.ID || fresh.Working.ID == r.Working.ID {
		t.Fatal("wrong execution/volume retention")
	}
	grown, err := s.Grow(t.Context(), Stopped{next, true}, Volumes, 2*testCapacity)
	if err != nil {
		t.Fatal(err)
	}
	if grown.Volumes.ID == r.Volumes.ID {
		t.Fatal("growth reused only copy")
	}
	if _, err := os.Stat(volume); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old artifact not reclaimed: %v", err)
	}
	for _, name := range []string{"metadata.db", "anonymous-id/opts.json", "anonymous-id/_data/value"} {
		out := filepath.Join(t.TempDir(), "dump")
		if err := tool(t.Context(), "debugfs", "-R", "dump "+name+" "+out, pathOf(t, s, grown.Volumes)); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(out)
		if err != nil || string(got) != "anonymous-volume-identity-and-metadata" {
			t.Fatalf("lost %s: %q %v", name, got, err)
		}
	}
	obs, err = s.Observe(t.Context(), next.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Volumes.Filesystem.CapacityBytes != 2*testCapacity || obs.Volumes.HostAllocatedBytes >= testCapacity {
		t.Fatalf("not grown sparse: %+v", obs.Volumes)
	}
	if _, err := s.Grow(t.Context(), Stopped{next, true}, Volumes, testCapacity); err == nil {
		t.Fatal("shrink accepted")
	}
	if err := s.DeleteExact(t.Context(), Stopped{next, true}, Volumes, r.Volumes.ID); !errors.Is(err, ErrStale) {
		t.Fatalf("old artifact deletion: %v", err)
	}
	if err := s.Purge(t.Context(), Stopped{next, true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ensure(t.Context(), next, Capacities{testCapacity, testCapacity}, false); !errors.Is(err, ErrPurged) {
		t.Fatalf("purge acknowledgment: %v", err)
	}
	if _, err := s.Ensure(t.Context(), next, Capacities{testCapacity, testCapacity}, true); err != nil {
		t.Fatal(err)
	}
}

func TestMissingCorruptAndRedirectedArtifactsFailClosed(t *testing.T) {
	identity, _, _ := testStore(t)
	if _, err := identity.Path(Artifact{ID: "../../escape"}); !errors.Is(err, ErrInventory) {
		t.Fatalf("accepted unsafe identity: %v", err)
	}
	for _, kind := range []string{"missing", "symlink", "hardlink", "corrupt", "unknown", "manifest"} {
		t.Run(kind, func(t *testing.T) {
			s, token, r := testStore(t)
			p := pathOf(t, s, r.Volumes)
			switch kind {
			case "missing":
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(pathOf(t, s, r.Working), p); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(p, filepath.Join(t.TempDir(), "alias")); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				f, err := os.OpenFile(p, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteAt(make([]byte, 1024), 1024)
				if err := errors.Join(err, f.Close()); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				if err := os.WriteFile(filepath.Join(s.directory, "unowned.ext4"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			case "manifest":
				if err := os.Remove(filepath.Join(s.directory, "manifest.json")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.Ensure(t.Context(), token, Capacities{testCapacity, testCapacity}, true); !errors.Is(err, ErrInventory) {
				t.Fatalf("replaced expected or corrupt inventory: %v", err)
			}
		})
	}
}

func TestInterruptedPublicationRecovery(t *testing.T) {
	for _, phase := range []string{"before-create", "partial-create", "verified-unpublished", "published", "deleted-before-journal-clear"} {
		t.Run(phase, func(t *testing.T) {
			s, token, r := testStore(t)
			old := *r.Volumes
			candidate := Artifact{ID: opaque(), Capacity: 2 * testCapacity}
			p := pathOf(t, s, &candidate)
			err := s.locked(t.Context(), func(j *journal) error {
				j.Pending = []Artifact{candidate}
				if err := s.save(j); err != nil {
					return err
				}
				if phase == "before-create" {
					return nil
				}
				if phase == "partial-create" {
					return os.WriteFile(p, []byte("interrupted filesystem creation"), 0o600)
				}
				if err := s.backend.GrowCopy(t.Context(), pathOf(t, s, &old), p, candidate.Capacity); err != nil {
					return err
				}
				candidate.UUID = old.UUID
				if phase == "verified-unpublished" {
					return nil
				}
				j.Topics[token.Topic].Volumes = &candidate
				j.Pending = []Artifact{old}
				if err := s.save(j); err != nil {
					return err
				}
				if phase == "deleted-before-journal-clear" {
					return os.Remove(pathOf(t, s, &old))
				}
				return nil
			})
			if err != nil {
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
			want, removed := old, candidate
			if phase == "published" || phase == "deleted-before-journal-clear" {
				want, removed = candidate, old
			}
			if obs.Resources.Volumes.ID != want.ID {
				t.Fatal("recovered wrong artifact")
			}
			if _, err := os.Stat(pathOf(t, s, &removed)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("left candidate/garbage: %v", err)
			}
		})
	}
}

func TestAtomicAdmissionAndRestartReservations(t *testing.T) {
	// The pair each topic needs is 1 GiB, so the slack absorbing unrelated host
	// writes between the callback's statfs and admission's can be 256 MiB and
	// still leave the loser short by three quarters of a pair.
	const pairDisk int64 = 512 << 20
	const slack int64 = 256 << 20
	zero := int64(0)
	inventory := func(context.Context) (Inventory, error) { return Inventory{Known: true}, nil }
	s, err := Open(t.TempDir(), Options{ReserveBytes: &zero, Inventory: inventory})
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]Token{}
	for _, topic := range []string{"first", "second"} {
		token, err := s.Claim(t.Context(), topic, 1, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Ensure(t.Context(), token, Capacities{pairDisk, pairDisk}, false); err != nil {
			t.Fatal(err)
		}
		tokens[topic] = token
	}
	first, second := tokens["first"], tokens["second"]
	// Deliberately reserve all real available space except one pair's potential
	// growth plus slack. This is root-runtime reservation input, not a fake
	// filesystem: the callback and admission statfs the same live filesystem at
	// different instants, so the slack absorbs unrelated host writes between
	// them. It stays far below the further pair (2*pairDisk) the loser needs.
	var budget atomic.Int64
	budget.Store(2*pairDisk + slack)
	s.inventory = func(context.Context) (Inventory, error) {
		var st unix.Statfs_t
		if err := unix.Statfs(s.directory, &st); err != nil {
			return Inventory{}, err
		}
		return Inventory{Known: true, AdditionalReservedBytes: int64(st.Bavail*uint64(st.Bsize)) - budget.Load()}, nil
	}
	other, err := Open(s.directory, Options{Inventory: s.inventory})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan Resources, 2)
	errs := make(chan error, 2)
	for i, tok := range []Token{first, second} {
		wg.Go(func() {
			store := s
			if i == 1 {
				store = other
			}
			r, err := store.Activate(t.Context(), tok)
			results <- r
			errs <- err
		})
	}
	wg.Wait()
	close(results)
	close(errs)
	wins := 0
	for err := range errs {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrSpace) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("admitted %d competing topics", wins)
	}
	var active Resources
	for r := range results {
		if r.Active {
			active = r
		}
	}
	reopened, err := Open(s.directory, Options{Inventory: s.inventory})
	if err != nil {
		t.Fatal(err)
	}
	loser := first
	if active.Token.Topic == first.Topic {
		loser = second
	}
	if _, err := reopened.Activate(t.Context(), loser); !errors.Is(err, ErrSpace) {
		t.Fatalf("lost restart reservation: %v", err)
	}
	if err := reopened.Release(t.Context(), Stopped{active.Token, true}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Activate(t.Context(), loser); err != nil {
		t.Fatal(err)
	}
	budget.Store(0)
	third, err := reopened.Claim(t.Context(), "third", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Ensure(t.Context(), third, Capacities{testCapacity, testCapacity}, false); !errors.Is(err, ErrSpace) {
		t.Fatalf("provisioning ignored reserve: %v", err)
	}
}

func TestUnknownInventoryAndManifestVersion(t *testing.T) {
	s, token, _ := testStore(t)
	never, err := s.Observe(t.Context(), "never-claimed")
	if err != nil || never.Resources.Token.Topic != "" || never.ObservedAt.IsZero() {
		t.Fatalf("never-claimed observation: %+v %v", never, err)
	}
	s.inventory = func(context.Context) (Inventory, error) { return Inventory{}, nil }
	if _, err := s.Activate(t.Context(), token); !errors.Is(err, ErrInventory) {
		t.Fatalf("unknown inventory admitted: %v", err)
	}
	if err := s.locked(t.Context(), func(j *journal) error { j.Version++; return s.save(j) }); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(s.directory, Options{Inventory: s.inventory}); !errors.Is(err, ErrInventory) {
		t.Fatalf("future manifest accepted: %v", err)
	}
	if _, err := Open(s.directory, Options{}); err == nil {
		t.Fatal("opened without an inventory callback")
	}
}

// Failing after a real copied artifact models a host writer exhausting the
// filesystem between admission and publication, without filling the shared host.
type interruptedGrowth struct{ E2FS }

func (b interruptedGrowth) GrowCopy(ctx context.Context, source, target string, capacity int64) error {
	if err := b.E2FS.GrowCopy(ctx, source, target, capacity); err != nil {
		return err
	}
	return &os.PathError{Op: "write", Path: target, Err: unix.ENOSPC}
}

func TestFailedGrowthPreservesOnlyPublishedCopy(t *testing.T) {
	s, token, r := testStore(t)
	s.backend = interruptedGrowth{}
	if _, err := s.Grow(t.Context(), Stopped{token, true}, Volumes, 2*testCapacity); !errors.Is(err, unix.ENOSPC) {
		t.Fatalf("host ENOSPC was hidden: %v", err)
	}
	s.backend = E2FS{}
	obs, err := s.Observe(t.Context(), token.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Resources.Volumes.ID != r.Volumes.ID || obs.Volumes.Filesystem.CapacityBytes != testCapacity {
		t.Fatal("failed growth replaced the retained copy")
	}
	if _, err := s.Grow(t.Context(), Stopped{token, true}, Volumes, 2*testCapacity); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedInitialProvisionAndPurge(t *testing.T) {
	s, token, r := testStore(t)
	// Model a committed purge whose first unlink completed before power loss.
	if err := s.locked(t.Context(), func(j *journal) error {
		j.Pending = []Artifact{*r.Working, *r.Volumes}
		j.Topics[token.Topic].Working = nil
		j.Topics[token.Topic].Volumes = nil
		j.Topics[token.Topic].Purged = true
		if err := s.save(j); err != nil {
			return err
		}
		return os.Remove(pathOf(t, s, r.Working))
	}); err != nil {
		t.Fatal(err)
	}
	obs, err := s.Observe(t.Context(), token.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if !obs.Resources.Purged || obs.Volumes != nil || obs.Working != nil {
		t.Fatal("purge intent did not survive restart")
	}
	if _, err := os.Stat(pathOf(t, s, r.Volumes)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purge did not finish unlink: %v", err)
	}
	newToken, err := s.Claim(t.Context(), "never-provisioned", 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	candidate := Artifact{ID: opaque(), Capacity: testCapacity}
	if err := s.locked(t.Context(), func(j *journal) error {
		j.Pending = []Artifact{candidate}
		if err := s.save(j); err != nil {
			return err
		}
		return os.WriteFile(pathOf(t, s, &candidate), []byte("partial format"), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ensure(t.Context(), newToken, Capacities{testCapacity, testCapacity}, false); err != nil {
		t.Fatal(err)
	}
}

func TestForgetRemovesOnlyAnEmptyTopic(t *testing.T) {
	s, token, _ := testStore(t)
	if err := s.Forget(t.Context(), Stopped{token, true}); err == nil {
		t.Fatal("forgot a topic still holding disks")
	}
	if err := s.Purge(t.Context(), Stopped{token, true}); err != nil {
		t.Fatal(err)
	}
	stale := token
	stale.Nonce = opaque()
	if err := s.Forget(t.Context(), Stopped{stale, true}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale custody accepted: %v", err)
	}
	if err := s.Forget(t.Context(), Stopped{token, false}); !errors.Is(err, ErrStopped) {
		t.Fatalf("unacknowledged stop accepted: %v", err)
	}
	if err := s.Forget(t.Context(), Stopped{token, true}); err != nil {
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
	if obs.Resources.Token.Topic != "" || obs.Resources.Purged {
		t.Fatalf("forgotten topic still in the manifest: %+v", obs.Resources)
	}
	if err := s.Forget(t.Context(), Stopped{token, true}); !errors.Is(err, ErrStale) {
		t.Fatalf("forgot an absent topic: %v", err)
	}
}
