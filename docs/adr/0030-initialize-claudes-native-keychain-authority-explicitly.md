# Initialize Claude's native Keychain authority explicitly

## Status

accepted 2026-10-26, supersedes [ADR 0013](0013-use-claudes-native-keychain-authority-on-macos.md)

Backend identity, credential transport, dialog and update-mode requirements superseded by
[ADR 0032](0032-use-the-shared-apple-tool-for-claude-keychain-access.md). Other decisions remain
accepted.

## Context

Native macOS Claude updates Keychain while the sandbox broker formerly updated a separate file.
Usage could therefore report a stale file credential despite working host sessions. An imported
access-token snapshot only postponed the problem until that snapshot expired.

Sharing native storage also requires native-compatible item creation. Modern Keychains assign
creator-dependent partitions: a node-created item is not equivalent to one created by Claude's
`/usr/bin/security` tool. The tool has no creation no-UI switch, and caller-side suppression does
not survive exec. An unlocked preflight cannot guarantee that background creation never prompts.

## Decision

Use Claude's native Keychain credential as the macOS authority for host Claude, sandbox OAuth
updates and Claude Code usage. Usage remains read-only and never refreshes OAuth credentials. Linux
retains its file-backed authority; OpenCode retains its separate native store. Explicit unrelated
custom catalog file sources remain configured file sources.

Create a missing native item only during the explicit node authorization action, also offered by
doctor. This action may show macOS dialogs. Use Claude's `/usr/bin/security` creation mechanism,
passing credential content through stdin, never argv, environment values or logs. Initialization
creates only the absent item and does not overwrite a concurrent login or import stale credentials.
It establishes storage/access for later login, not a fabricated signed-in account.

Automatic usage and sandbox operations never create a missing item or open authorization dialogs.
They report missing setup distinctly from denied access, locked storage or malformed credentials.
The first sandbox login requires this initialization when no native item exists. Existing native
logins do not gain that prerequisite. Once initialized, sandbox login and refresh update the item
through the node's native identity, with its own authorization. Helper creation does not prove the
node's read/update permissions.

Preserve unrelated fields, native item identity and existing ACLs when updating. Refuse an observed
host payload change as a generation conflict. Native Keychain updates do not offer payload CAS
against arbitrary external writers; follow Claude's actual refresh-lock protocol if one exists, not
a private lock claimed to coordinate native Claude. Shared storage requires native Claude and the
broker to recover each other's refresh-token rotations.

Resolve the same effective Claude profile for the shipped broker source, usage and diagnostics.
Support the default profile and only native-proven custom mappings; report unproven mappings as
unsupported instead of choosing another login. The shipped `source.native: claude-code` marker
selects native Keychain on macOS and its file mapping on Linux; preserve guest sentinel seeding.

Do not automatically copy, merge or delete old credential files or import-cache items. Keychain wins
when stores disagree. Doctor diagnoses and offers explicit authorization, not credential migration.
Required upgrade actions belong in the upgrading change file.

## Consequences

- Host sessions, sandbox updates and usage share the macOS native authority; sandbox guest files
  still contain sentinels, not host tokens.
- A Mac without a Claude item needs one explicit setup step before first sandbox login. Background
  operations remain noninteractive, including when storage locks between operations.
- Node upgrades can require renewed permission. Keep consent, visibility and definitive native
  completion as described in
  [IDL 0041](../idl/0041-wait-for-definitive-native-keychain-completion.md) and creation mechanics
  in [IDL 0042](../idl/0042-create-claude-items-with-claudes-native-tool.md).
- This does not introduce per-topic account isolation or change MCP topic credentials.
