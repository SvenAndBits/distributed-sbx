package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type Store struct {
	directory      string
	backend        Backend
	initialReserve int64
	inventory      func(context.Context) (Inventory, error)
}

// journal is the single atomic ownership and admission transaction. Pending
// artifacts are unpublished candidates or published-away garbage, never live disks.
type journal struct {
	Version      int
	ReserveBytes *int64
	Topics       map[string]*Resources
	Pending      []Artifact
}

func Open(directory string, options Options) (*Store, error) {
	path, err := filepath.Abs(directory)
	if err != nil {
		return nil, fmt.Errorf("resolve storage directory: %w", err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, fmt.Errorf("create storage directory: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect storage directory: %w", err)
	}
	// The store directory itself must not be a symlink: the node's own artifacts
	// would then be redirected by whoever controls the link. Symlinked ancestors
	// are the host's business (/var and macOS TMPDIR are commonly links) and the
	// directory is opened by path under a lock held on a file inside it.
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: symlink store directory", ErrInventory)
	}
	if options.Inventory == nil {
		return nil, errors.New("storage requires an inventory callback")
	}
	s := &Store{directory: path, backend: options.Backend, initialReserve: 5 * GiB, inventory: options.Inventory}
	if options.ReserveBytes != nil {
		s.initialReserve = *options.ReserveBytes
	}
	if s.initialReserve < 0 {
		return nil, errors.New("negative host reserve")
	}
	if s.backend == nil {
		s.backend = E2FS{}
	}
	err = s.locked(context.Background(), func(*journal) error { return nil })
	return s, err
}

func opaque() string { return hex.EncodeToString(randomBytes()) }

// crypto/rand.Read is documented never to return an error; it panics instead.
func randomBytes() []byte { b := make([]byte, 16); rand.Read(b); return b }

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16 && strings.ToLower(id) == id
}
func validCapacity(n int64) bool { return n >= minimumCapacity && n%capacityAlignment == 0 }

func (s *Store) Path(a Artifact) (string, error) {
	// Artifact identities are generated internally, never topic-derived paths.
	if !validID(a.ID) {
		return "", fmt.Errorf("%w: invalid artifact identity", ErrInventory)
	}
	return filepath.Join(s.directory, a.ID+".ext4"), nil
}

func regular(path string) (os.FileInfo, error) {
	i, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect artifact: %w", err)
	}
	if !i.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrInventory, path)
	}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return nil, fmt.Errorf("inspect artifact links: %w", err)
	}
	if st.Nlink != 1 {
		return nil, fmt.Errorf("%w: artifact has multiple hard links", ErrInventory)
	}
	return i, nil
}

func (s *Store) locked(ctx context.Context, fn func(*journal) error) (resultErr error) {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("acquire storage lock: %w", err)
	}
	// Each call opens its own flock description, serializing Store instances and
	// processes as well as goroutines. The private parent is never renamed.
	fd, err := unix.Open(filepath.Join(s.directory, "lock"), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open storage lock: %w", err)
	}
	f := os.NewFile(uintptr(fd), "storage lock")
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock storage: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, unix.Flock(fd, unix.LOCK_UN)) }()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("storage operation canceled: %w", err)
	}
	j, err := s.load()
	if err != nil {
		return err
	}
	if err := s.validate(j); err != nil {
		return err
	}
	// Version 1 artifacts predate seed reporting. Preserve their identities and
	// bytes, with no inferred seed, before publishing the version 2 journal.
	if j.Version == 1 {
		j.Version = manifestVersion
		if err := s.save(j); err != nil {
			return err
		}
	}
	if err := s.recover(j); err != nil {
		return err
	}
	return fn(j)
}

func (s *Store) load() (result *journal, resultErr error) {
	path := filepath.Join(s.directory, "manifest.json")
	_, err := regular(path)
	if errors.Is(err, os.ErrNotExist) {
		entries, err := os.ReadDir(s.directory)
		if err != nil {
			return nil, fmt.Errorf("inventory new store: %w", err)
		}
		for _, e := range entries {
			// A lost manifest is not permission to replace existing operator data.
			if e.Name() != "lock" && e.Name() != "manifest.next" {
				return nil, ErrInventory
			}
		}
		reserve := s.initialReserve
		j := &journal{Version: manifestVersion, ReserveBytes: &reserve, Topics: map[string]*Resources{}}
		return j, s.save(j)
	}
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open storage manifest: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	var j journal
	if err := d.Decode(&j); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInventory, err)
	}
	var extra json.RawMessage
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, ErrInventory
	}
	// Version handling: version 1 is migrated after inventory validation; newer
	// or unknown journals cannot authorize any artifact changes.
	if (j.Version != 1 && j.Version != manifestVersion) || j.Topics == nil || j.ReserveBytes == nil || *j.ReserveBytes < 0 {
		return nil, ErrInventory
	}
	return &j, nil
}

func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
	}
	return errors.Join(f.Sync(), f.Close())
}

func (s *Store) save(j *journal) error {
	data, err := json.Marshal(j)
	if err != nil {
		return fmt.Errorf("encode storage manifest: %w", err)
	}
	next := filepath.Join(s.directory, "manifest.next")
	// An interrupted atomic write is disposable; a redirected one is not ours.
	if _, err := regular(next); err == nil {
		if err := os.Remove(next); err != nil {
			return fmt.Errorf("remove unpublished manifest: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create storage manifest: %w", err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(next, filepath.Join(s.directory, "manifest.json")); err != nil {
		return fmt.Errorf("publish storage manifest: %w", err)
	}
	return syncDirectory(s.directory)
}

func (s *Store) validate(j *journal) error {
	owned := map[string]bool{}
	check := func(a Artifact, pending bool) error {
		path, err := s.Path(a)
		if err != nil || !validCapacity(a.Capacity) || owned[a.ID+".ext4"] {
			return ErrInventory
		}
		owned[a.ID+".ext4"] = true
		i, err := regular(path)
		if pending && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: expected %s: %w", ErrInventory, a.ID, err)
		}
		if !pending && i.Size() != a.Capacity {
			return fmt.Errorf("%w: artifact size mismatch", ErrInventory)
		}
		// Pending provisioning may be a partial image with no superblock yet.
		// Live disks, including attached disks, must retain their recorded UUID.
		if !pending || a.UUID != "" {
			uuid, err := readUUID(path)
			if err != nil {
				return err
			}
			if !validID(a.UUID) || uuid != a.UUID {
				return fmt.Errorf("%w: artifact UUID mismatch", ErrInventory)
			}
		}
		return nil
	}
	for topic, r := range j.Topics {
		if r == nil || topic == "" || r.Token.Topic != topic || !validID(r.Token.Nonce) || (r.Purged && r.Volumes != nil) {
			return ErrInventory
		}
		if r.Active && (r.Working == nil || r.Volumes == nil) {
			return ErrInventory
		}
		for _, a := range []*Artifact{r.Working, r.Volumes} {
			if a != nil {
				if err := check(*a, false); err != nil {
					return err
				}
			}
		}
	}
	for _, a := range j.Pending {
		if err := check(a, true); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return fmt.Errorf("inventory storage directory: %w", err)
	}
	for _, e := range entries {
		if e.Name() == "lock" || e.Name() == "manifest.json" {
			continue
		}
		if e.Name() == "manifest.next" {
			if _, err := regular(filepath.Join(s.directory, e.Name())); err != nil {
				return err
			}
			continue
		}
		if !owned[e.Name()] {
			return fmt.Errorf("%w: unowned entry %s", ErrInventory, e.Name())
		}
	}
	return nil
}

func (s *Store) recover(j *journal) error {
	if len(j.Pending) == 0 {
		return nil
	}
	for _, a := range j.Pending {
		path, err := s.Path(a)
		if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove unpublished artifact: %w", err)
		}
	}
	if err := syncDirectory(s.directory); err != nil {
		return err
	}
	j.Pending = nil
	return s.save(j)
}

func custody(j *journal, token Token) (*Resources, error) {
	r := j.Topics[token.Topic]
	if r == nil || r.Token != token {
		return nil, ErrStale
	}
	return r, nil
}

func stopped(j *journal, proof Stopped) (*Resources, error) {
	r, err := custody(j, proof.Token)
	if err != nil {
		return nil, err
	}
	if !proof.Acknowledged {
		return nil, ErrStopped
	}
	return r, nil
}

func clone(r *Resources) Resources {
	c := *r
	if r.Metadata != nil {
		metadata := *r.Metadata
		metadata.AppliedSettings = append(json.RawMessage(nil), r.Metadata.AppliedSettings...)
		c.Metadata = &metadata
	}
	if r.Working != nil {
		a := *r.Working
		if a.Seed != nil {
			seed := *a.Seed
			a.Seed = &seed
		}
		c.Working = &a
	}
	if r.Volumes != nil {
		a := *r.Volumes
		c.Volumes = &a
	}
	return c
}

func disk(r *Resources, kind Kind) (**Artifact, error) {
	switch kind {
	case Working:
		return &r.Working, nil
	case Volumes:
		return &r.Volumes, nil
	default:
		return nil, errors.New("unknown disk kind")
	}
}

func (s *Store) Claim(ctx context.Context, topic string, generation, operation uint64, previous *Stopped) (Token, error) {
	var result Token
	err := s.locked(ctx, func(j *journal) error {
		if topic == "" || generation == 0 || operation == 0 {
			return errors.New("topic, generation and operation are required")
		}
		if r := j.Topics[topic]; r != nil {
			if r.Token.Generation == generation && r.Token.Operation == operation {
				result = r.Token
				return nil
			}
			if generation < r.Token.Generation || operation <= r.Token.Operation {
				return ErrStale
			}
			if previous == nil || previous.Token != r.Token || !previous.Acknowledged {
				return ErrStopped
			}
			if generation != r.Token.Generation && r.Working != nil {
				return errors.New("reclaim working disk before changing generation")
			}
			r.Active = false
		} else {
			j.Topics[topic] = &Resources{}
		}
		result = Token{Topic: topic, Generation: generation, Operation: operation, Nonce: opaque()}
		j.Topics[topic].Token = result
		return s.save(j)
	})
	return result, err
}

func (s *Store) admission(ctx context.Context, j *journal, extra int64) error {
	if s.inventory == nil {
		return ErrInventory
	}
	i, err := s.inventory(ctx)
	if err != nil {
		return err
	}
	if !i.Known || i.AdditionalReservedBytes < 0 || extra < 0 {
		return ErrInventory
	}
	needed := uint64(*j.ReserveBytes)
	var active uint64
	add := func(n int64) error {
		if n < 0 || uint64(n) > ^uint64(0)-needed {
			return ErrInventory
		}
		needed += uint64(n)
		return nil
	}
	if err := add(i.AdditionalReservedBytes); err != nil {
		return err
	}
	if err := add(extra); err != nil {
		return err
	}
	for _, r := range j.Topics {
		if !r.Active {
			continue
		}
		for _, a := range []*Artifact{r.Working, r.Volumes} {
			// Guest writes/discards do not take our lock. Subtracting sampled
			// allocation from capacity can undercount against a different statfs
			// instant. Full capacity is a conservative bound on additional growth
			// regardless of allocation/discard ordering; stopped disks use statfs.
			if err := add(a.Capacity); err != nil {
				return err
			}
			active += uint64(a.Capacity)
		}
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(s.directory, &stat); err != nil {
		return fmt.Errorf("measure backing filesystem: %w", err)
	}
	free := stat.Bavail * uint64(stat.Bsize)
	if needed > free {
		return spaceError(needed, free, parts{
			reserve: uint64(*j.ReserveBytes), roots: uint64(i.AdditionalReservedBytes),
			adding: uint64(extra), active: active,
		})
	}
	return nil
}

// parts are the amounts a storage reservation adds up to, in bytes.
type parts struct{ reserve, roots, adding, active uint64 }

// spaceError names what the reservation consists of, with labels true for
// every admission caller: the node's Docker storage reserve; the inventory's
// reservations for VMs in the runtime (root disks, managed or not, including a
// pending boot's, and a golden image builder's Docker capacity); the full
// capacity of the Docker disk being created or grown, which is zero for
// activation and runtime-only boots; and the Docker disk capacities of running
// topics. A part that is zero is left out.
func spaceError(needed, free uint64, p parts) error {
	var named []string
	for _, part := range []struct {
		label string
		bytes uint64
	}{
		{"Docker storage reserve", p.reserve},
		{"runtime VM reservations", p.roots},
		{"requested Docker disk", p.adding},
		{"Docker disks of running topics", p.active},
	} {
		if part.bytes != 0 {
			named = append(named, part.label+" "+size(part.bytes))
		}
	}
	return fmt.Errorf("%w: need %s (%s), available %s",
		ErrSpace, size(needed), strings.Join(named, ", "), size(free))
}

func size(n uint64) string { return fmt.Sprintf("%.1f GiB", float64(n)/float64(GiB)) }

func (s *Store) allocated(a Artifact) (int64, error) {
	path, err := s.Path(a)
	if err != nil {
		return 0, err
	}
	if _, err := regular(path); err != nil {
		return 0, err
	}
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, fmt.Errorf("measure artifact allocation: %w", err)
	}
	const allocationBlock = 512
	return st.Blocks * allocationBlock, nil
}

// publishDisk records an exclusive candidate before the backend can write it.
// Crashes before adoption discard only the candidate; after adoption only old.
func (s *Store) publishDisk(ctx context.Context, j *journal, r *Resources, kind Kind, capacity int64, repair bool, template *Template) error {
	slot, err := disk(r, kind)
	if err != nil {
		return err
	}
	old := *slot
	if !validCapacity(capacity) {
		return errors.New("capacity must be MiB aligned and at least 16 MiB")
	}
	if old != nil && capacity <= old.Capacity && !repair {
		return errors.New("growth must increase capacity")
	}
	// Reserve the full candidate while the old allocation still exists.
	if err := s.admission(ctx, j, capacity); err != nil {
		return err
	}
	a := Artifact{ID: opaque(), Capacity: capacity}
	if old != nil {
		a.Seed = old.Seed
	} else if kind == Working && template != nil {
		seed := template.Seed
		a.Seed = &seed
	}
	j.Pending = []Artifact{a}
	if err := s.save(j); err != nil {
		return err
	}
	path, err := s.Path(a)
	if err != nil {
		return err
	}
	if old == nil {
		if kind == Working && template != nil && template.Source != nil {
			err = s.backend.Clone(ctx, template.Source, path, capacity)
			// Cache availability must not block a fresh working disk. Clean the
			// failed candidate through the journal before publishing an empty one;
			// retained disks and store failures never take this fallback.
			if err != nil {
				reason := fmt.Sprintf("clone golden disk %s: %v", template.Seed.GoldenID, err)
				if err := s.recover(j); err != nil {
					return err
				}
				return s.publishDisk(ctx, j, r, kind, capacity, false, &Template{Seed: WorkingSeed{Reason: reason}})
			}
		} else {
			err = s.backend.Create(ctx, path, capacity, Layout(kind))
		}
	} else {
		source, pathErr := s.Path(*old)
		if pathErr != nil {
			return pathErr
		}
		if repair {
			// RecoverFilesystem, the only repairing caller, asserts the backend
			// before any journal mutation; there is no second refusal here.
			err = s.backend.(RecoveryBackend).RepairCopy(ctx, source, path)
		} else {
			err = s.backend.GrowCopy(ctx, source, path, capacity)
		}
	}
	if err != nil {
		return fmt.Errorf("prepare disk candidate: %w", err)
	}
	info, err := regular(path)
	if err != nil {
		return err
	}
	if info.Size() != capacity {
		return ErrInventory
	}
	fs, err := s.backend.Inspect(ctx, path)
	if err != nil {
		return fmt.Errorf("verify disk candidate: %w", err)
	}
	if fs.NeedsRecovery {
		return fmt.Errorf("%w: candidate disk was not left clean", ErrRecovery)
	}
	if fs.CapacityBytes != capacity {
		return errors.New("verified filesystem capacity differs from requested capacity")
	}
	a.UUID, err = readUUID(path)
	if err != nil {
		return err
	}
	if old != nil && old.UUID != a.UUID {
		return fmt.Errorf("%w: copied disk changed UUID", ErrInventory)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open verified candidate for sync: %w", err)
	}
	err = errors.Join(f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := syncDirectory(s.directory); err != nil {
		return err
	}
	*slot = &a
	if kind == Volumes {
		r.Purged = false
	}
	j.Pending = nil
	if old != nil {
		j.Pending = []Artifact{*old}
	}
	if err := s.save(j); err != nil {
		return err
	}
	return s.recover(j)
}

func (s *Store) Ensure(ctx context.Context, token Token, capacities Capacities, acknowledgePurge bool) (Resources, error) {
	return s.ensure(ctx, token, capacities, acknowledgePurge, nil)
}

// EnsureFromTemplate seeds only a missing working disk. Existing disks retain
// their bytes and seed outcome; volumes always follow normal custody rules.
func (s *Store) EnsureFromTemplate(ctx context.Context, token Token, capacities Capacities, acknowledgePurge bool, template Template) (Resources, error) {
	// Disk integrity: an oversized or unreadable cache is not a valid source,
	// but unlike a missing retained disk it may be replaced with an empty disk.
	if template.Source != nil {
		info, err := template.Source.Stat()
		if err != nil {
			template.Seed = WorkingSeed{Reason: fmt.Sprintf("inspect golden disk: %v", err)}
			template.Source = nil
		} else if info.Size() > capacities.Working {
			template.Seed = WorkingSeed{Reason: fmt.Sprintf("golden disk size %d bytes exceeds working capacity %d bytes", info.Size(), capacities.Working)}
			template.Source = nil
		}
	}
	if template.Source == nil && template.Seed.Reason == "" {
		// Every empty-disk cache fallback needs a persistent explanation.
		template.Seed = WorkingSeed{Reason: "golden disk unavailable"}
	}
	return s.ensure(ctx, token, capacities, acknowledgePurge, &template)
}

func (s *Store) ensure(ctx context.Context, token Token, capacities Capacities, acknowledgePurge bool, template *Template) (Resources, error) {
	var result Resources
	err := s.locked(ctx, func(j *journal) error {
		r, err := custody(j, token)
		if err != nil {
			return err
		}
		if r.Active {
			return ErrStopped
		}
		if r.Purged && !acknowledgePurge {
			return ErrPurged
		}
		for _, item := range []struct {
			kind     Kind
			capacity int64
		}{{Volumes, capacities.Volumes}, {Working, capacities.Working}} {
			slot, err := disk(r, item.kind)
			if err != nil {
				return err
			}
			if *slot != nil {
				if (*slot).Capacity != item.capacity {
					return errors.New("existing capacity differs: use Grow")
				}
				path, err := s.Path(**slot)
				if err != nil {
					return err
				}
				fs, err := s.backend.Inspect(ctx, path)
				if err != nil {
					return fmt.Errorf("inspect retained disk: %w", err)
				}
				// An unclean stop leaves a replayable journal. The caller repairs
				// a copy with RecoverFilesystem; nothing is attached until it does.
				if fs.NeedsRecovery {
					return fmt.Errorf("%w: recover the %s disk before provisioning", ErrRecovery, item.kind)
				}
			} else if err := s.publishDisk(ctx, j, r, item.kind, item.capacity, false, template); err != nil {
				return err
			}
		}
		result = clone(r)
		return nil
	})
	return result, err
}

func (s *Store) Activate(ctx context.Context, token Token) (Resources, error) {
	var result Resources
	err := s.locked(ctx, func(j *journal) error {
		r, err := custody(j, token)
		if err != nil {
			return err
		}
		if r.Working == nil || r.Volumes == nil {
			return ErrInventory
		}
		if !r.Active {
			for _, a := range []*Artifact{r.Working, r.Volumes} {
				path, err := s.Path(*a)
				if err != nil {
					return err
				}
				fs, err := s.backend.Inspect(ctx, path)
				if err != nil {
					return fmt.Errorf("inspect disk before attachment: %w", err)
				}
				// A guest must never mount a journal it did not write.
				if fs.NeedsRecovery {
					return fmt.Errorf("%w: recover disk %s before attachment", ErrRecovery, a.ID)
				}
			}
			r.Active = true
			// A previous stop acknowledgment cannot authorize deleting a new boot.
			r.Token.Nonce = opaque()
			if err := s.admission(ctx, j, 0); err != nil {
				return err
			}
			if err := s.save(j); err != nil {
				return err
			}
		}
		result = clone(r)
		return nil
	})
	return result, err
}

func (s *Store) Release(ctx context.Context, proof Stopped) error {
	return s.locked(ctx, func(j *journal) error {
		r, err := stopped(j, proof)
		if err != nil {
			return err
		}
		r.Active = false
		return s.save(j)
	})
}

func (s *Store) remove(j *journal, r *Resources, kinds []Kind) error {
	r.Active = false
	for _, kind := range kinds {
		slot, err := disk(r, kind)
		if err != nil {
			return err
		}
		if *slot != nil {
			j.Pending = append(j.Pending, **slot)
			*slot = nil
		}
		if kind == Volumes {
			r.Purged = true
		}
	}
	if err := s.save(j); err != nil {
		return err
	}
	return s.recover(j)
}

// Forget drops a topic's manifest entry, including its purge marker, once the
// topic owns no artifacts. A topic holding either disk keeps its entry: the
// manifest is the only record of what those files belong to.
func (s *Store) Forget(ctx context.Context, proof Stopped) error {
	return s.locked(ctx, func(j *journal) error {
		r, err := stopped(j, proof)
		if err != nil {
			return err
		}
		if r.Working != nil || r.Volumes != nil {
			return errors.New("purge or delete both disks before forgetting a topic")
		}
		delete(j.Topics, proof.Token.Topic)
		return s.save(j)
	})
}

func (s *Store) ReclaimWorking(ctx context.Context, proof Stopped) error {
	return s.locked(ctx, func(j *journal) error {
		r, err := stopped(j, proof)
		if err != nil {
			return err
		}
		return s.remove(j, r, []Kind{Working})
	})
}

func (s *Store) Purge(ctx context.Context, proof Stopped) error {
	return s.locked(ctx, func(j *journal) error {
		r, err := stopped(j, proof)
		if err != nil {
			return err
		}
		return s.remove(j, r, []Kind{Working, Volumes})
	})
}

func (s *Store) DeleteExact(ctx context.Context, proof Stopped, kind Kind, artifactID string) error {
	return s.locked(ctx, func(j *journal) error {
		r, err := stopped(j, proof)
		if err != nil {
			return err
		}
		slot, err := disk(r, kind)
		if err != nil {
			return err
		}
		if *slot == nil || (*slot).ID != artifactID {
			return ErrStale
		}
		return s.remove(j, r, []Kind{kind})
	})
}

func (s *Store) Grow(ctx context.Context, proof Stopped, kind Kind, capacity int64) (Resources, error) {
	var result Resources
	err := s.locked(ctx, func(j *journal) error {
		r, err := stopped(j, proof)
		if err != nil {
			return err
		}
		slot, err := disk(r, kind)
		if err != nil {
			return err
		}
		if *slot == nil {
			return ErrInventory
		}
		r.Active = false
		if err := s.publishDisk(ctx, j, r, kind, capacity, false, nil); err != nil {
			return err
		}
		result = clone(r)
		return nil
	})
	return result, err
}

func (s *Store) Observe(ctx context.Context, topic string) (Observation, error) {
	var result Observation
	err := s.locked(ctx, func(j *journal) error {
		result.ReserveBytes = *j.ReserveBytes
		r := j.Topics[topic]
		if r == nil {
			// An absent topic has never been claimed in this intact store. The
			// caller must compare hub-owned identities before provisioning it.
			result.ObservedAt = time.Now().UTC()
			return nil
		}
		result.Resources = clone(r)
		for _, item := range []struct {
			a   *Artifact
			out **DiskObservation
		}{{r.Working, &result.Working}, {r.Volumes, &result.Volumes}} {
			if item.a == nil {
				continue
			}
			n, err := s.allocated(*item.a)
			if err != nil {
				return err
			}
			d := &DiskObservation{Artifact: *item.a, HostAllocatedBytes: n}
			// An attached filesystem must never be subjected to offline inspection.
			if !r.Active {
				path, err := s.Path(*item.a)
				if err != nil {
					return err
				}
				fs, err := s.backend.Inspect(ctx, path)
				if err != nil {
					return fmt.Errorf("observe offline filesystem: %w", err)
				}
				// A disk an unclean stop left dirty is still observable: the host
				// allocation stands, only the guest usage is unknown until repair.
				d.NeedsRecovery = fs.NeedsRecovery
				if !fs.NeedsRecovery {
					d.Filesystem = &fs
				}
			}
			*item.out = d
		}
		result.ObservedAt = time.Now().UTC()
		return nil
	})
	return result, err
}
