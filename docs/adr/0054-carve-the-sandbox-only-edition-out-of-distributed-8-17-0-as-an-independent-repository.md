# Carve the sandbox-only edition out of Distributed 8.17.0 as an independent repository

## Status

accepted 2026-11-24

## Context

Distributed 8.17.0 is a harness around Claude Code and OpenCode: it launches agent sessions,
forwards their terminals to the hub, and adds MCP tools, archives, mounts, artifacts, reviews and
other features around them. The operator wants an edition that keeps only sandbox-based topic
management: pick a node, select integrations, create the topic, and work in it through shell
terminals. Sessions, host topics and most hub extras are left out.

The parent repository is private and lives under a different account. The edition lives in its own
private repository. The carve-out removes roughly half of the parent's 300k-line tree, and some kept
parts change shape: terminals and guest tools are keyed to the topic instead of a session.

Ways to relate the two editions:

- A shared core that both editions build on. Both editions stay coupled, and the parent repository
  has to change to provide the core.
- A subset generated from the parent repository on each upstream change. The removal touches node,
  hubd, protocol, web, Electron, MCP catalog, packaging and tests, and kept code is rewritten, which
  a generated subset would have to repeat for every upstream change.
- **An independent one-time copy.** Chosen by the operator.

The parent's Git history and pull request refs contain the full private tree. A history rewrite or
force-push cannot remove commits that GitHub keeps for pull requests (`refs/pull/*`).

Operators of the parent edition have hubd databases with records of features this edition removes.

## Decision

- The edition starts as a copy of the Distributed tree at `v8.17.0` (commit `d4a3ad5c`). After the
  copy, the two repositories share no code, history or tooling.
- Upstream fixes are ported by hand when the operator wants them. There is no mechanism to pull
  later upstream changes.
- The removal work happens in a private staging repository. The edition's own repository receives
  the finished tree as one initial commit, so no commit of the parent's tree is part of its history
  or pull request refs.
- Decision records that describe kept behaviour are carried over with their numbers. Records of
  removed features are deleted. New records continue the numbering.
- Only clean installs are supported. There is no upgrade path from a parent edition database.

## Consequences

- The edition can remove and reshape code without keeping parent code paths working.
- A fix made in the parent after 8.17.0 reaches the edition only through a manual port; nothing
  reports which fixes are missing.
- Pull requests during the removal are reviewed in the staging repository; the final repository has
  no review history for that work.
- Without an upgrade path, the hubd schema can start from one baseline
  ([IDL 0104](../idl/0104-squash-the-hubd-schema-to-one-baseline-migration.md)), and removed
  features need no data migration.
- Names and version line:
  [ADR 0055](0055-keep-the-distributed-names-as-a-convenience-and-version-the-edition-on-its-own-line.md).
