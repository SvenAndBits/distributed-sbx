# Use the shared Apple tool for Claude Keychain access

## Status

accepted 2026-10-28, supersedes
[ADR 0031](0031-allow-macos-managed-keychain-partition-permissions.md), the backend identity,
credential transport, dialog and update-mode requirements in
[ADR 0030](0030-initialize-claudes-native-keychain-authority-explicitly.md) and
[IDL 0041](../idl/0041-wait-for-definitive-native-keychain-completion.md), and
[IDL 0042](../idl/0042-create-claude-items-with-claudes-native-tool.md).

## Context

Claude Code accesses its credential through `/usr/bin/security`. A write through Distributed's own
Security.framework identity can regenerate partition permissions without `apple-tool:`, causing the
next Claude helper to request authorization again. Claude's short helper deadlines can expire while
a macOS dialog remains unanswered.

Using the same Apple executable for both readers and writers avoids this cross-identity write path.
[Claudemeter PR 2](https://github.com/ymzkmct/Claudemeter/pull/2) implements that approach. It has
different transport, authorization and update semantics from direct native calls.

## Decision

Use exactly `/usr/bin/security` for all macOS Claude credential payload reads, initialization and
updates. Metadata-only native APIs may select the item, identify its owning Keychain and observe
store status. Do not retain a direct native payload writer or a second credential authority.

Retain the effective Claude profile, account and selected native store for usage, sandbox OAuth and
diagnostics. Usage remains read-only. Linux file authority and OpenCode's separate store are
unchanged. Require real host-Claude and broker refresh interoperability before accepting the
feature.

Accept these tool semantics explicitly:

- Credential payloads may be passed in writer arguments. They are exposed to process inspection for
  the helper's entire lifetime, including waits for macOS dialogs. Never place credentials in logs,
  diagnostics, environment variables or persistent transport files. Capture read output only in
  memory.
- Helper calls can display macOS dialogs, including during automatic reads, writes and checks. There
  is no no-dialog guarantee. Report failures and unfinished observations honestly.
- Updates use the tool's `-U` upsert behavior. If the selected item disappears between reading and
  writing, the tool can create it. Ordinary missing-item reads do not initialize storage;
  intentional initialization remains a separate foreground action.

Preserve unrelated credential fields and normal selected-item identity. Keep caller validation and
observed-change checks best effort; an external writer can still overwrite Distributed's update, or
vice versa. Add no stronger synchronization, credential merging or compare-and-swap.

Wait for definitive write completion. A diagnostic deadline does not establish write cancellation or
rollback. Never automatically restore old tokens or retry an uncertain provider rotation. Keep the
running-daemon diagnostic distinct from an offline check: the relevant context is the daemon's
account, profile and security session invoking the shared tool, not its own code-signing grant.

Do not restore ACLs, collect or store the Keychain password, patch Claude, or introduce a custom
credential-writing helper. An expected explicit Keychain path must exist before calling the tool; do
not let a missing test store silently select the operator's default Keychain.

## Alternatives considered

- Direct Security.framework payload writes: regenerate partition memberships under Distributed's
  identity and disrupt the CLI reader.
- Restore partition permissions after writing: requires additional authorization and does not
  provide a proven password-free, noninteractive restoration path.
- Wait for a Claude helper change: does not address our writes removing the shared tool's
  membership.
- **Use the same Apple executable for credential reads and writes, accepting its explicit
  trade-offs.**

## Consequences

- Distributed's own payload writes no longer use a competing code identity against Claude's helper.
- External native writers, locked stores and changed authorization can still cause dialogs or
  failure.
- Writer arguments expose credentials for as long as the helper runs; this is an accepted security
  trade-off, not a claim that exposure lasts only milliseconds.
- Offline and daemon checks observe shared-tool access in their respective contexts; they do not
  prove permanent authorization or provider validity.
