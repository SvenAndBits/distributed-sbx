# Keep sandbox runtime state under one node-owned data root

## Status

accepted 2026-10-18

## Context

The microsandbox runtime defaults to `~/.microsandbox` for VMs, snapshots, images and its own logs.
That default clashes with a stock `msb` installation on the same machine, fixes the layout the node
has to live with, and cannot be moved to another drive without an environment variable the node did
not control. New node-owned data, runtime logs and instrumentation samples, needed a home too.
Sandbox state was experimental, and a compatibility layer for the old location would have been code
to keep forever.

## Decision

The node owns sandbox paths. One configured data root (`DISTRIBUTED_DATA_DIR`, default
`~/.distributed/data`) holds the runtime home, which the node sets as `MSB_HOME` for itself, the
runtime and the sandbox session wrapper, ignoring an inherited value, and a directory per kind of
node-owned data beside it. Harness sessions get no `MSB_HOME`; their environment is the harness
allowlist. The runtime is only a writer under directories the node names; the node decides
locations, retention and cleanup.

The cut is hard: no migration of `~/.microsandbox`, no compatibility read of the old location. The
node never deletes `~/.microsandbox`, which may belong to a stock `msb`; the upgrade step tells the
operator to stop old VMs and remove it by hand, and the doctor reports it without touching it.

## Consequences

- An operator can point a node at any drive; a missing configured directory stops the node rather
  than being replaced with an empty one.
- Every new kind of sandbox data gets a method on the data root and a directory beside `runtime/`.
- The root's length is bounded by the runtime's longest socket path.
- Operators who upgraded had to recreate their sandboxes once; the change shipped with an
  `upgrading` note and no doctor migration.
