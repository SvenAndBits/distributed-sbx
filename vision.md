# distributed-sbx

distributed-sbx gives one operator isolated places to run code and coding agents on their own
machines. Each topic is a Linux microVM on a node the operator chose. The operator works in it
through ordinary shell terminals and, where the project's image installs Claude Code or OpenCode,
starts it there by hand; the harness keeps its own models, tools and conversation history inside the
guest.

## Keep the terminal at the center

The terminal is the workspace. The operator can leave a terminal running, return from another client
and see the screen as it is. The hub shows facts it can observe, such as a topic's lifecycle,
pending approvals and network denials, and does not interpret terminal output.

The operator decides how topics are named and ordered.

## Isolate by default

A topic runs in its own VM and never falls back to the host. Its network is closed except for the
hosts its project allows. Credentials reach the guest as placeholders substituted on the wire toward
their authorized destinations; private keys stay in hubd. Each integration — managed Docker, Vault,
Fleet, the hub MCP server — is chosen per topic, and access that needs a decision asks the operator.

A project gives a topic a stable repository identity across machines without fixing a filesystem
path. A topic without a project is equally valid.

## Keep durable state in one place

Hubd holds the only database. A node keeps its sandboxes' disks and managed Docker volumes and
reports what it observes; it does not keep its own record of topics. Durability means a stopped
topic keeps its disks, not that a process survives a restart.

## Non-goals

- Replacing the native harness, or adding cost and token accounting.
- Turning the hub into a multi-user collaboration or access-control system.
- Running work on the host outside a sandbox.
- Managing repositories, branches or worktrees.
- Moving a running topic between machines.

[Architecture](ARCHITECTURE.md) describes the system as built. The [README](README.md) links to
operator guides.
