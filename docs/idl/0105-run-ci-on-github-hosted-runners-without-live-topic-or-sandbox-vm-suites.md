# Run CI on GitHub-hosted runners without live-topic or sandbox VM suites

Status: accepted 2026-11-24

## The Problem

The parent's CI runs on a private self-hosted runner fleet with its own runner image, including
macOS, VM and scheduled jobs, and this edition's repository has no access to those runners and
should cost little to run.

## Options Considered

- Port the parent's workflows to GitHub-hosted runners, including the sandbox VM suites. Declined by
  the operator to keep CI cheap.
- Run the suites that need a live topic against a test-only fake sandbox. Offered and declined by
  the operator.
- **One workflow, `ci.yml`, with a single `ubuntu-latest` job on pull requests that runs `make
  lint`, `make test` and `make build` through devbox, plus the change file and changelog checks.**

## Rationale

The operator asked for GitHub-hosted runners only and a minimal, budget-friendly set. The sandbox VM
suites are assumed to work because they work in the parent project, and they run locally on a
machine that can boot a VM. Suites that need a live topic are deleted
([ADR 0056](../adr/0056-run-every-topic-in-a-sandbox.md)).

## Notes

- The job cancels superseded runs, caches dependencies and skips documentation-only changes.
- The job runs the Go tests without the race detector (`RACE=0`), which was most of its time. Local
  runs of `make test` and `make ci` keep the detector on.
- No macOS job, no VM job, no scheduled run, no self-hosted label and no secret.
- `make test` must pass on a plain runner; whatever needed the parent's runner image is fixed or
  tagged out.
- A change that touches the VM runtime, guest preparation, the guest image or node terminals runs
  `make sandbox-smoke` on an Apple Silicon Mac and records the result in its pull request.
- Release builds, including macOS, run in a separate workflow on manual dispatch.
