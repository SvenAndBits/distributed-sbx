# Allow macOS-managed Keychain partition permissions

## Status

superseded by [ADR 0032](0032-use-the-shared-apple-tool-for-claude-keychain-access.md), originally
accepted 2026-10-28, supersedes the partition-permission preservation requirement in
[ADR 0030](0030-initialize-claudes-native-keychain-authority-explicitly.md) and
[IDL 0041](../idl/0041-wait-for-definitive-native-keychain-completion.md).

## Context

Native Keychain data updates can regenerate the item's partition memberships, removing an existing
application membership even when the item's persistent identity and other access controls remain
unchanged. Partition memberships are access permissions, not merely serialized metadata.

The inspected native interfaces do not establish an atomic data-and-partition-preserving write.
Restoring partition permissions separately requires authorization the background node does not have
and can prompt. A copied access object does not establish password-free, noninteractive restoration.

## Decision

Retain the authority, initialization, profile, visibility and definitive-completion policies in ADR
0030 and IDL 0041. Ordinary updates remain data-only native writes by the node. Preserve the
selected item's identity, unrelated credential fields and other application access controls, but
allow macOS to regenerate partition memberships. Do not promise preservation of every existing
application's partition access.

Require actual host Claude and node interoperability across refreshes rather than unchanged
partition memberships. Permission regeneration alone does not prove interoperability, and successful
reads alone do not prove write access.

Do not add ACL restoration, stored Keychain passwords or helper writers. Keep credential
coordination best effort: no stronger synchronization, merging or compare-and-swap is introduced. An
external writer can still overwrite Distributed's update, or vice versa. Never restore old tokens
after a refresh or claim that an unfinished write rolled back.

## Alternatives considered

- Require every partition membership to remain unchanged: unsupported by the observed native write.
- Restore exact permissions after writing: adds authorization and partial-failure requirements that
  cannot satisfy the background no-prompt policy through the inspected interfaces.
- **Accept macOS-managed partition permissions and verify actual reader/writer interoperability.**

## Consequences

- macOS can change or remove an existing application's partition access during credential updates.
- Identity, unrelated fields and other access controls remain preservation requirements.
- Permission and interoperability failures remain visible; no automatic ACL repair or token rollback
  hides them.
