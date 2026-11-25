# Sandbox topics without a project

## Status

accepted 2026-11-09

## Context

A sandboxed topic takes all of its sandbox settings from its project. These come from the checkout's
`.distributed/sandbox.yaml` and the hub's per-project configuration. The guest's working directory
is a fresh clone of the project's repository. Hubd refuses a sandboxed topic without a project ("a
sandboxed topic needs a project"). Topics about no project ("ad-hoc topics") can only run on the
host. They start in the node's home directory and have no lifecycle.

Operators use topics for administrative work through the Distributed MCP that concerns no project:
fleet machines, mounts, hub settings and other topics. A sandbox is the safer placement for this
work. The MCP, `distributed-mounts` and `distributed-fleet` reach hubd through the node, not the
guest network, so they need no project.

Alternatives considered:

- **A fixed built-in sandbox configuration.** This is the least to build. But it gives the operator
  no way to open network hosts, enable Docker or run setup commands for administrative topics.
- **Treating the node's home directory as the checkout.** This would reuse the project path
  unchanged. But checkout-relative keys (`host.expose`, `env.files`, `secrets.sources`, a build
  context) would then read the operator's home directory on the node.
- **One hub-wide configuration for all ad-hoc sandbox topics.** This is the chosen option.

## Decision

An ad-hoc topic can be sandboxed. Host placement stays the default for ad-hoc topics in the New
topic dialog. With Sandbox selected, the Directory field is hidden.

All ad-hoc sandbox topics read one hub-wide sandbox configuration, held by hubd. It uses the same
YAML format as a project's hub configuration. The Projects list shows it as a fixed "No project"
entry. The entry opens only the configuration editor, without the Dockerfile part. It has no mounts,
ideas, Docker cache or credentials, and it cannot be renamed, moved or deleted. When no
configuration is saved, ad-hoc sandboxes use defaults: the default image, a closed network, no
Docker, and default CPUs and memory. Sandbox is therefore always offered for ad-hoc topics on
sandbox-capable nodes.

The configuration refuses on save every key that needs a checkout: `build`, `host.expose`,
`env.files` and `secrets.sources`. It also refuses a hub Dockerfile. Builders stay keyed by project
([IDL 0050](../idl/0050-key-sandbox-builders-by-upstream-project-identity.md)).

The guest clones nothing. Sessions and terminals start in the guest user's home directory. The node
reads no host directory for an ad-hoc sandbox topic.

An ad-hoc sandbox topic has the full lifecycle of a project sandbox: prepare, Restart, Destroy &
recreate, Park, Archive and Delete. Restart applies changes to the hub-wide configuration. It is
reconciled like a project sandbox. Breakout stays refused, as for every sandboxed topic. Related
project snapshots stay selectable. Cloud integrations are not offered.

Managed Docker storage works per topic. Ad-hoc sandboxes have no golden working disk
([ADR 0039](0039-clone-sandbox-docker-working-disks-from-a-project-golden-disk.md)) and no Docker
cache, because both are keyed per project.

The operator API gains get, set and delete routes for the configuration, and a route that appends
allowed hosts. MCP tools mirror them, as agreed with the operator:

- `get_adhoc_sandbox_config`: **allow**.
- `set_adhoc_sandbox_config`, `delete_adhoc_sandbox_config` and `allow_adhoc_sandbox_hosts`:
  **approval**.

These levels match the project configuration tools
([ADR 0006](0006-mirror-every-hub-api-change-in-the-mcp-catalog.md)). A denied host's "allow" action
in an ad-hoc sandbox topic writes to this configuration.

## Consequences

"Sandboxed" no longer implies "has a project". Lifecycle creation, prepare, restart, reconcile and
Fleet authority must key on placement rather than on the presence of a project. Guest preparation
must install the Distributed tools without a clone.

One configuration applies to every ad-hoc sandbox topic. Different administrative topics cannot have
different network rules, except by creating a project.

Ad-hoc sandboxes cannot build a custom image. A project is still required for that.

Hubd gains one persisted record, the hub-wide configuration. This needs a schema migration. Existing
topics are unchanged.
