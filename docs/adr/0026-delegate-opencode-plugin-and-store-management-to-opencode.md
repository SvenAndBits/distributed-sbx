# Delegate OpenCode plugin and store management to OpenCode

## Status

accepted 2026-10-11

## Context

OpenCode V2 runs a shared background service and installs plugins into its own global configuration.
The first V2 integration draft added machinery around it: a custom resolver for plugin packages, a
watcher for plugin activation, a second OpenCode instance, and code creating OpenCode's SQLite
store. Every such piece duplicates something upstream does, tracks an upstream internal and breaks
when it changes. The operator objected to "convoluted extra steps".

## Decision

Distributed uses OpenCode's own mechanisms and does not care about its internals:

- Plugin setup runs OpenCode's embedded installer for every package-looking spec, best effort in
  both placements, and touches only OpenCode's global configuration documents. An install failure is
  a warning, never a failed harness setup. OpenCode enables and disables plugins by id.
- The node asks OpenCode for its paths and never creates OpenCode's database; a missing store is a
  doctor finding.
- One normal shared OpenCode service per placement; no second instance, resolver, activation watcher
  or handshake.

Before building process discovery, schema copies, validators of upstream formats or handshakes,
check whether OpenCode already provides the behavior, and ask the operator first.

## Consequences

- Less code and no coupling to OpenCode internals; an upstream change in plugin resolution needs no
  change here.
- A plugin that fails to install is only a warning the operator reads in the harness-setup notice.
- Pre-cutover V1 archives are handled by IDL 0028 ("Keep pre cutover opencode v1 archives readable
  only", deleted).
- Preservation of the shared service during cleanup is ADR 0029 ("Preserve shared opencode services
  during session cleanup", deleted).
