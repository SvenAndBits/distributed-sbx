# Consume a minimal engine fork for virtio-fs shutdown

Status: accepted 2026-11-07

## The Problem

The selected libkrun engine can deadlock during graceful shutdown when its virtio-fs queue handler
consumes the worker's stop event without terminating the outer event loop.

## Options Considered

- Keep the engine unchanged, report the defect upstream and wait for an upstream repair.
- **Create a minimal `gitii-labs/libkrun` fork, fix stop propagation with a deterministic
  regression, and consume its reviewed commit directly.**

## Rationale

The queue handler can consume the only stop event and return to `epoll_wait` while device reset
waits for the worker's join. Captured host stacks confirm both sides of this wait. Longer timeouts,
a second stop request, forced shutdown and an intermittently successful run do not correct the
worker loop.

The operator approved the fork after this defect was established. This is a narrow exception to the
earlier unchanged-engine decision, not permission to vendor the engine or refresh its independent
dependency declarations locally. The account cannot push to the upstream repository.

## Notes

- Fork from upstream `krun` commit `11a8f86131a24d4f273fe5870b2b7b6ef56063e0`, including its Linux
  host-memory discard correction. That commit still contains the shutdown defect.
- Limit the fork change to propagating worker termination and its regression. Preserve queue
  notification, cursor and session-state behavior.
- Consume the fixed fork by Git commit after independent review and passing engine CI. Runtime
  publication still requires a fresh matched VM to stop gracefully and pass the affected lifecycle
  checks. Do not count force-stop cleanup as graceful shutdown.
- Keep engine source outside the Microsandbox tree. No vendored copy, compatibility path or new
  engine release scheme is introduced.
- This affects the runtime used for sandbox placement on Linux and Apple Silicon. Host-only sessions
  do not acquire a dependency on the engine.
