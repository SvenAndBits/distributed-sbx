# Run every topic in a sandbox

## Status

accepted 2026-11-24

## Context

Distributed 8.17.0 places a topic either on the host, in a directory on the node, or in a microVM
sandbox. The operator's scope for this edition is sandbox-based topic management; host topics are
left out.

The node's VM runtime is built with the `sandboxvm` build tag and needs the microsandbox runtime.
`make ci` builds and unit-tests the node without it.

The parent's browser and end-to-end suites that need a live topic, session or terminal run on host
topics, because the CI machines cannot boot a VM. Without host placement they have nothing to run
on. A test-only fake sandbox that would let them run without a VM was offered and declined by the
operator.

## Decision

- Every topic, project or ad-hoc, runs in a sandbox. Host placement is removed from the node, hubd,
  the hub and the doctor, and a node command for an unsandboxed topic is refused.
- The node built without the `sandboxvm` tag stays as a stub that reports no sandbox capability, so
  `make ci` builds and unit-tests the node without the VM runtime.
- No automated suite runs on a live topic. The suites that need one are deleted. Terminals, files,
  Fleet, relay and lifecycle in the app are verified by hand on a real machine.
- The `sandboxvm` suites under `daemon/sandbox/` and `daemon/node/` stay and run locally on a
  machine that can boot a VM, not in CI
  ([IDL 0105](../idl/0105-run-ci-on-github-hosted-runners-without-live-topic-or-sandbox-vm-suites.md)).

## Consequences

- Code paths that branch on placement lose their host branch: terminals, files, stats, relay, Fleet,
  lifecycle, worktree surfacing and the New topic dialog's Placement and Directory fields.
- A node without the VM runtime can run no topic.
- Behaviour that only a live topic exercises has no automated coverage in CI. A change to the VM,
  guest preparation or terminals relies on `make sandbox-smoke` run by hand and on manual checks.
- The repository rule to support both host and sandbox placement no longer applies.
