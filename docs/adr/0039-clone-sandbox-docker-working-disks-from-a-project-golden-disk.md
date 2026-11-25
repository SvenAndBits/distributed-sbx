# Clone sandbox Docker working disks from a project golden disk

## Status

accepted 2026-11-02

## Context

A sandboxed topic's Docker working disk holds the image store. It is created empty at topic
creation, deleted on Park and Archive, and discarded on Destroy & recreate, so every fresh boot
pulls the project's images again. A project whose agents start a database and a few services through
Compose waits minutes for pulls that are identical for every topic of that project on that node. The
guest can only reach narrow public Docker Hub endpoints and approved private registries, so the
pulls cannot be moved to the host either.

A separate CI runner project solves the same problem for CI runners with a golden container disk: an
ext4 file holding a pulled image store, built in a dedicated microVM and reflinked per runner. Its
image set is learned from what jobs pulled, it is one disk per daemon, and it refuses hosts without
reflink support. Distributed's storage store forbids reflink-shared copies so that removing a
working disk releases its data, runs on plain ext4 and on APFS, and must never let a cache block a
topic.

## Decision

Each project gets a golden working disk per node: an ext4 image whose Docker data root holds the
image references the project declares under `docker.cache` in `sandbox.yaml`. The set is declared,
never learned; it is the resolved list of `images` plus the images of the selected Compose services,
minus `exclude` patterns
([IDL 0068](../idl/0068-key-golden-disk-staleness-on-the-resolved-image-list.md)).

Every fresh working disk, at creation, Unpark, Unarchive and Destroy & recreate, is a clone of the
current golden disk, grown offline to the topic's working capacity. The clone shares extents where
the host filesystem can (`FICLONE` on Linux, `clonefile` on APFS) and is a verified sparse copy
otherwise. Where the filesystem can clone, the node holds a golden disk's blocks once. Admission
sees the golden store through the filesystem's free space, since it lives under the same data root,
and counts a running builder's disks at full capacity; the cache report carries the store's
allocated bytes.

The cache never blocks or fails a topic. A stale golden disk is still cloned and the rebuild runs
afterwards. A missing golden disk, a failed clone, or a golden disk larger than the topic's working
capacity gives the topic an empty working disk, and the reason is reported to the hub. hubd triggers
each check with a command that carries the project, its repository source, the checkout directory,
the hub's companion configuration layer, the hub's default working capacity for new sandbox topics,
the approved guest registry hosts and the VM image inputs of the project's latest topic on that
node, because the node composes no configuration and holds none of these once the project's last
topic is gone. The node fetches and fast-forwards the shared checkout first, under a per-checkout
lock that preparations take shared and fetches take exclusively, then composes the configuration. It
sends the command after a successful prepare, activate or recreate report has stored the image
provenance, when a Park or Archive is reported, after a topic's cleanup, and for a Rebuild; there is
no timer. Waiting for success gives a project's first check the digest of the image that actually
booted, without delaying topic preparation for a cache build.

A build runs in a dedicated microVM from the image the command's inputs resolve to, only when the
runtime cache already holds it and the builder holds it against release, with the project's network
policy, cpus and memory, on a working disk of the hub's default working capacity. It pulls each
reference, stops Docker and containerd, removes the engine id, checks and shrinks the disk, and
installs it atomically. One build runs per node at a time, admitted on disk like a topic and
deferred when refused. A reference that fails to pull is recorded as skipped and the disk is
installed with the rest; a set whose build failed is not retried until it changes. The builder
authenticates to approved `guest: true` registries as a `golden` caller scoped to the node and
project, because a builder is not a topic
([IDL 0069](../idl/0069-authorize-golden-builder-pulls-through-a-node-minted-project-caller.md)).

Golden disks live in a node-owned directory beside the runtime home
([ADR 0024](0024-keep-sandbox-runtime-state-under-one-node-owned-data-root.md)), keyed by the
project's builder key
([IDL 0050](../idl/0050-key-sandbox-builders-by-upstream-project-identity.md)), with their own
manifest and crash recovery. They are kept until the project's cache list is removed or the operator
deletes them; topic deletion does not touch them. The hub shows cache state per project and node and
offers Rebuild and Delete acting on one node, as REST routes and MCP tools. The manifest binds every
cache key to its hub project ID. Delete cancels that project's active builder and removes all of its
keys on the node, including keys retained across repository renames. It requires no upstream
repository lookup, configuration or image acquisition, so it also works after upstream removal.

## Consequences

- A `docker pull` of a declared image inside a topic is a manifest check instead of a download, on
  first creation and after every Park.
- Tags are frozen at build time. A tag that moves to a new digest is served from the golden disk
  until the declared list changes or the operator rebuilds.
- The storage backend's no-shared-extents rule now applies to growth copies only; a clone may share
  extents with its golden disk and keeps its ext4 UUID, since rewriting the UUID of a checksummed
  filesystem touches every group descriptor and defeats sharing.
- Allocation reporting over-counts shared extents; this is accepted over a FIEMAP-based count.
- The node gains a second kind of VM, the builder, and a second node-owned data directory; both need
  crash recovery and cleanup.
- hubd gains a `golden` caller kind in vault grant resolution and a `golden-check` command.
- Every lifecycle hook of a project with `docker.cache` fetches and fast-forwards its shared
  checkout, which until now moved only on Restart.
- `compose-go` becomes a node dependency.
- Nothing already installed changes shape; no upgrade note is needed.
