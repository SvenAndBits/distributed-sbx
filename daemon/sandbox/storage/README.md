# Topic Docker disk ownership

`Store` owns raw ext4 artifacts and a version-2 atomic manifest in a private node directory. It does
not own runtime root disks or snapshots. Working data mounts at `WorkingMount`; the entire retained
Docker volume store mounts at `VolumesMount`. The retained disk includes metadata and anonymous
identities, not just `_data`.

## Integration ordering

1. Reconcile the runtime's existing attachments and root reservations. If hubd records retained
   artifact identities, compare them with `Observe` before provisioning: a lost whole store is not a
   new topic.
2. `Claim` custody with monotonically increasing operation and nondecreasing generation. Advancing
   custody requires acknowledged previous VM exit and disk detach. Reclaim working data before
   changing generation.
3. `Ensure` the offline disks, or `EnsureFromTemplate` with an open project golden disk, then
   `Activate` before attaching or booting. **Use Activate's returned token**: it rotates the nonce
   to invalidate earlier stop evidence. Persist/forward the exact artifact identities and token.
4. After verified exit and detach, call `Release`, `ReclaimWorking`, `Grow`, or explicitly confirmed
   `Purge` using acknowledged `Stopped` evidence. A timeout is not stop evidence. The storage
   package cannot query runtime attachment state. Topic deletion ends with `Forget`, which drops the
   manifest entry and its purge marker once the topic holds no artifacts; a topic still holding
   either disk is refused.
5. `Observe` returns the current token and identities for restart reconciliation. Persisted active
   reservations remain active until acknowledged stop. Attached filesystem usage is unknown here;
   the guest observer supplies that measurement.

Root admission must share lifecycle serialization with these calls. The mandatory inventory callback
supplies **additional potential growth**, excluding blocks already allocated and already counted by
filesystem free space. Either reserve roots before `Activate` or serialize root and Docker
reservation changes together. Unknown inventory refuses admission. Stopped files consume actual host
blocks; active disks reserve their whole capacity. Growth admission includes the candidate's whole
capacity while the old artifact remains. External host writers can still exhaust the filesystem:
write/tool failures are returned and never trigger volume deletion.

The caller keeps the directory private and prevents arbitrary writers, renames, mounts or attachment
changes outside lifecycle serialization. A process-shared file lock serializes all package
operations across store handles and processes. Filesystem operations are not context-interruptible
while waiting for that lock; the context is checked after acquisition and passed to disk tools.

## Persistence and recovery

Every manifest publication writes an exclusive temporary file, fsyncs it, renames it and fsyncs the
parent. A candidate's identity is journaled before creation. Candidates are verified and fsynced
before adoption; the same atomic manifest publication adopts the candidate and journals the previous
artifact for removal. Recovery removes only exact journaled, non-live identities. Interrupted
deletions are completed even if an earlier unlink succeeded. Missing expected live files, unexpected
entries, symbolic links, hard links, invalid identities and unsupported manifest versions fail
closed.

Never-provisioned volumes can be created. Explicit deletion leaves a durable purge marker and
requires acknowledgment before creating new volumes. Working reclaim leaves retained volume identity
intact across generation changes.

`EnsureFromTemplate` clones only a missing working disk. A missing or oversized template or a failed
clone creates an empty working disk with a seed reason. The working artifact records its golden ID
or fallback reason through growth and filesystem recovery, until reclamation. Templates never
replace retained disks or bypass custody, inventory checks, admission or purge acknowledgment.

A format change must preserve these artifacts and implement an explicit version migration.

## Backend and verification

`E2FS` uses real `mke2fs`, `e2fsck`, `resize2fs` and raw sparse files. It never mounts filesystems
or requires loop devices. An injected `Backend` can use runtime-owned tools on macOS; the default
requires host e2fsprogs and reports missing tools. Growth copies all ext4 content without reflinks
and verifies the new capacity. On Linux the copy walks the source's allocated ranges with
`SEEK_DATA`/`SEEK_HOLE`, so it costs the allocated data; on other hosts, and on filesystems that do
not report extents, it falls back to reading the whole capacity and writing only nonzero blocks.
Either way the candidate is sparse and shares no extents with the source.

Focused tests use real small ext4 images and `debugfs` to prove preservation of metadata and data,
publication/deletion crash states, custody fencing, inventory refusals and concurrent admission.
ENOSPC is injected after a real grow-copy to exercise failure recovery without filling the shared
host. Runtime mount ordering, fresh Docker daemon recovery and actual VM shutdown are
integration-owner tests; this package cannot prove them with a filesystem test.
