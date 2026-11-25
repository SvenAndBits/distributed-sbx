# Managed sandbox Docker and storage

Every topic has the Docker and Storage cards and can run managed Docker.

## Image and settings

Every topic is pinned to an exact version of the combined default image,
`ghcr.io/svenandbits/distributed-sandbox`, at creation: the current version — the one `latest`
points at — unless an older published one is chosen. The version is stored on the topic, carried on
every lifecycle command, and shown on the topic's lifecycle beside the base version the guest itself
reports. **Destroy & recreate keeps the version**; changing it is a Destroy & recreate that names
another one, and a Restart never changes it, because it boots the disk it already has. Only versions
at or above the contract floor — **2.0.0**, the first published against contract `2` — are offered,
and the per-architecture tags (`X.Y.Z-amd64`, `X.Y.Z-arm64`) are not: a topic boots the
multi-architecture index. Listing the versions needs the operator's `ghcr.io` credential from Hub
Settings, because the package is private; without it, or with a registry that will not answer, the
topic is not created rather than pinned to a guess. A project that declares an `image` or a `build`
of its own boots that instead, and its topic's pin simply goes unused.

The guest must use the default sandbox image or a derivative that retains its contract. Contract
version `2` is recorded in `/etc/distributed-sandbox/contract`, with the base version in
`/etc/distributed-sandbox/base-version`. Derivatives must retain the managed init, configuration and
services as well as these markers. Unsupported images fail preparation; the node does not install
missing guest services. The base provides Debian systemd, Docker Engine, Compose and Buildx, and no
emulation of another architecture: on Apple Silicon only arm64 images run.

Init and services run as guest root; terminals and setup commands use the image's non-root user.
Access to the guest Docker socket grants guest-root-equivalent capabilities, not access to the host
Docker socket or host files. Init still runs with Docker OFF. `/run` must be boot-ephemeral,
including on snapshot restoration, and `/var/run` resolves there.

New project topics inherit the managed Docker default from Hub Settings. Topics without a project
default to Docker **OFF**. The operator can override either default in the **New topic** dialog.
Each topic stores its own desired toggle and capacities. Saving a topic change does not change its
running engine, disks or network policy. Use the explicitly confirmed **Restart** to apply it. The
Docker card is the switch alone; a restart owed, the engine's health and the readiness probe's
reason are read on the Sandbox status card, and the engine's own journal is read with `journalctl -u
docker` in a sandbox terminal. ON requires a ready engine and the correct mounts: a missing disk,
failed service or wrong storage driver fails preparation with a named cause. OFF suppresses the
service, socket activation and managed containers, and detaches rather than deletes both Docker
disks.

distributed-sbx starts the engine, not project workloads or Compose. Ordinary Restart and OFF/ON
retain container definitions, so Docker's own restart policies govern their return. After Stop or
Archive, the project's normal start command must recreate containers and explicitly reattach wanted
volumes.

The managed network contribution permits narrow public Docker Hub registry, anonymous-token and blob
download destinations only when Docker is **applied ON**, on fresh and restored boots. Saving the
toggle alone does not change it. Applying OFF removes only this contribution; a separately granted
project rule remains. This does not open general internet access. Credentials used to build or pull
the sandbox image on the node authorize nothing in the guest, and the hub's stored registry
credentials never reach one.

A private registry the guest pulls from needs an `integrations.registries` mapping approved with
`guest: true`. For each such mapping, an applied-ON boot opens that exact authority and the
preparation points the image user's Docker CLI at `docker-credential-distributed`, which mints a
one-hour token from the mapping's service account per pull. Withdrawing the approval removes both at
the topic's next restart. [`vault-configuration.md`](vault-configuration.md) has the configuration
and [`registry-credentials.md`](registry-credentials.md) the distinction between the two.

## What is retained

There are three storage classes:

- **Root:** the managed root/snapshot, including checkout files and native conversation state.
- **Docker working data:** a disposable ext4 disk at `/var/lib/distributed-docker`, holding Docker
  and containerd state, image layers, container definitions and writable layers, engine-managed
  logs, and caches outside volumes. Docker uses ext4-backed `overlay2`.
- **Docker volumes:** a separate retained ext4 disk mounted at
  `/var/lib/distributed-docker/docker/volumes` before the engine initializes. It holds the complete
  volume store, including the metadata database and local-driver option files, not just `_data`.

Every Docker-managed local filesystem volume is retained regardless of what it contains: named,
anonymous and empty volumes, including Buildx caches stored in volumes. Names/IDs, labels, driver
options, permissions and filesystem metadata travel with the data. Anonymous volumes remain
addressable by their original IDs; newly created containers are not automatically attached to them.
Buildx state outside a retained volume is working data and is reclaimed with it.

External/plugin-backed and bind-backed volumes retain their Docker metadata, but distributed-sbx
does not copy or guarantee the external data source. Checkout bind mounts follow checkout retention.
A log copied into the checkout or written into a volume follows that location's retention. This is
not an external-volume backup service. Docker's explicit deletion semantics still apply, including
`--rm`, `volume rm`, `volume prune` and Compose volume deletion.

| Action                                     | Root and native conversations                                                                    | Docker working data                                             | Complete Docker volume store                                    |
| ------------------------------------------ | ------------------------------------------------------------------------------------------------ | --------------------------------------------------------------- | --------------------------------------------------------------- |
| Ordinary Restart (not stopped or archived) | Preserve; live processes stop                                                                    | Preserve                                                        | Preserve                                                        |
| Disable, then Restart                      | Preserve                                                                                         | Preserve, detached                                              | Preserve, detached                                              |
| Enable, then Restart                       | Preserve                                                                                         | Reattach; create only if never provisioned or explicitly purged | Reattach; create only if never provisioned or explicitly purged |
| Stop or Archive, including while OFF       | Stop whole VM, including agents and terminals; retain root/native state                          | Delete only after confirmed safe stop and detach                | Preserve                                                        |
| Start                                      | Restart: boot the retained root with the current configuration; a failed sandbox is only unfiled | Fresh disk on enabled execution after reclaim                   | Reattach                                                        |
| Unarchive                                  | Activate filing; leave the topic stopped until Start                                             | Fresh disk on enabled execution after reclaim                   | Reattach                                                        |
| Destroy & recreate                         | Discard the root; unfile a stopped or archived topic                                             | Discard; recreate when enabled                                  | Preserve across environment generations                         |
| Delete Docker data                         | Stop whole VM; preserve root/conversations; leave stopped                                        | Delete                                                          | Delete after explicit volume-loss confirmation                  |
| Force stop                                 | Unclean stop; retain disks without promising application consistency                             | Preserve                                                        | Preserve                                                        |
| Delete topic                               | Delete with the VM                                                                               | Delete exact owned disk                                         | Delete exact owned disk                                         |

Root snapshots do not contain the extra disks and are not a historical multi-disk rollback. Restart
uses the current retained volume data with its associated root. Missing or corrupt expected storage
is an error, never permission to substitute an empty disk. Node-owned versioned manifests and volume
artifacts are durable operator data; preserve them together. A hubd database backup alone does not
back up the node's volume contents.

## Golden working disk

A project can declare Docker images to pre-populate each node's fresh working disks in
`.distributed/sandbox.yaml`:

```yaml
docker:
  cache:
    images:
      - postgres:16
    compose:
      - file: docker-compose.yaml
        profiles: [dev]
        services: [db]
    exclude:
      - '^ghcr\.io/acme/private/'
```

Each Compose entry accepts a file path or an ordered list of files. The node evaluates the selected
services' image references using the Compose files and their `.env`, not its process environment.
Included files, extended files and environment files must stay inside the checkout after symlink
resolution; remote includes are refused. Services without an `image` contribute nothing. Explicit
`images` are added, `exclude` regular expressions remove matching references, and the sorted unique
list determines staleness. Images are pulled, never built or learned from topic usage. A moved tag
does not make the list stale.

For a project declaring a cache, successful preparation, activation or recreation, Stop or Archive,
and topic cleanup trigger a fetch and fast-forward of the shared host checkout before checking the
list. A checkout that cannot advance is checked as it stands. Preparation reads and checkout copies
share a read lock; fetches hold it exclusively. These checks advance the checkout even without a
Restart. There is no rebuild timer.

One builder runs per node, in a dedicated microVM using the project's cached VM image, CPU, memory
and network policy. It builds within the hub's default working capacity, then stops Docker and
containerd and shrinks the disk offline. Disk admission or an unavailable cached VM image defers the
build until another check. Private pulls require an enabled, current guest-registry approval from a
non-archived topic of the project on that node; the newest matching approval is selected. When no
such approval exists, that private reference is skipped. Failed pulls are recorded as skipped when
other pulls succeed; insufficient capacity or failure of every pull fails the build. An unchanged
list is not retried after failure or partial success unless a forced rebuild is requested.

Every fresh Docker working disk can clone the installed golden disk, including after Stop, Archive
or Destroy & recreate. Linux reflinks and APFS clones share blocks where supported; other
filesystems use a verified sparse copy. Stale golden disks remain usable while rebuilding. A missing
disk, failed clone or golden disk larger than the topic's capacity produces an empty working disk
with a stored reason. Existing working disks are not reseeded, and retained Docker volumes are never
replaced by cache contents.

Golden disks live under `golden/` beside the node's runtime home. Topic deletion does not delete
them. Removing the declared cache list or explicitly deleting the cache removes the project's
templates on that node, including keys retained across repository renames. Golden allocation reduces
host free space; running builder disks also reserve their full capacity. Reported allocated bytes
can count shared blocks more than once.

The project's **Docker cache** section shows each node's last reported state, build time, disk size,
allocated bytes and image references, including skipped pulls. Reports remain visible while a node
is disconnected. **Rebuild** fetches the checkout and forces another build on the selected node,
including when the image list has not changed. **Delete** confirms removal of that project's golden
disks on the selected node and cancels its builder; topic working disks and retained volumes are
unchanged. Actions require the node to be connected. A later cache check can build a deleted cache
again while its declaration remains.

A sandbox topic's **Storage** card shows the stored reason when its working disk was created empty
instead of using a golden disk.

## Filing, interruption and deletion

Stop and Archive record filing immediately, including offline, with durable pending suspend/reclaim
work. Pending is not evidence that processes stopped or bytes were reclaimed. On reconnect the node
resumes that operation. It stops topic processes, quiesces Docker and stops the whole VM.

Working-disk removal requires confirmed VM termination and detach. Graceful-shutdown failure leaves
disks intact and reports cleanup failure for retry. **Force stop** is separately confirmed, records
an unclean shutdown and preserves the disks; it does not claim application-consistent data or that
reclamation succeeded. Unarchive, and Start while the suspend is still pending, cancel and fence
obsolete suspend/reclaim work before execution can restart. Activation itself does not boot a VM;
Start on a stopped topic restarts it. Start on a topic whose sandbox failed only unfiles it: Destroy
& recreate rebuilds a failed sandbox. Restart is refused on a stopped or archived topic. Destroy &
recreate on a stopped topic also starts the topic, and on an archived topic also unarchives it.

**Delete Docker data** separately confirms both volume loss and interruption of agents/terminals. It
safely stops the whole VM, deletes both Docker disks and obsolete metadata, and leaves the VM
stopped. Root, conversations, filing state and desired Docker settings stay intact. Its durable
purge acknowledgment permits empty provisioning on the next enabled execution; if Docker is OFF,
provisioning waits until enable is applied. An unconfirmed stop prevents deletion. **Destroy &
recreate** is not a substitute for this action: it preserves volumes while replacing the root.

## Capacities and observations

Defaults are **8 GiB root, 32 GiB working data and 8 GiB volumes**, with a configurable **5 GiB
per-node host free-space reserve**. Hub defaults affect future topics only. Capacity is a sparse
disk limit, not an upfront physical allocation. Topic capacity changes are grow-only and require a
controlled Restart; shrinking is unsupported. Growth must verify a replacement copy before atomic
publication and retain the old artifact until recovery ownership is settled. If the runtime lacks a
safe growth API, growth fails rather than resizing the only retained copy. Root growth is not
available until the runtime provides that API.

Boot, enable and grow must reserve potential additional growth atomically across concurrent topics
on the backing filesystem. Stopped/detached disks and retained snapshots count actual allocation;
confirmed working-disk reclamation releases its reservation. Unknown inventory is not free space.
Unrelated host writers can still cause ENOSPC; that is an explicit failure, never permission to
delete volume data.

Configured capacity, guest filesystem usage, host allocation and estimated reclaimable bytes are
different facts. Shared base images are node-level storage, not a full charge to every topic.
Reflink-sharing root snapshots may report overlapping allocated blocks; their sum is not unique host
consumption. Reclaimable bytes are an estimate where measurable, not guaranteed free space. Actual
reclaim requires detaching and deleting the host-owned working artifact, not merely deleting guest
files or retaining it in snapshots/reflinks.

The Storage card uses the latest timestamped observation retained by hubd, including for stopped,
archived and offline topics. Viewing it does not boot a VM. Stale or unavailable values must remain
distinguishable from measured zero; guest usage can be unavailable while host allocation is known.
There is no per-volume browser or general Docker administration UI.

## Older images

The doctor does not convert guests, repair old images or export their data, and updating the node
does not update an existing guest snapshot. To move a topic built on an image that predates managed
Docker, export the data you need, adopt the latest supported base or a compliant derivative, and use
**Destroy & recreate**. A project moving to managed Docker removes its own Docker packages, daemon
configuration, launch scripts and Docker storage workarounds. Projects still budget CPU and memory
and supply their workload start commands.
