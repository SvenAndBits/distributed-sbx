# Use Claude's native Keychain authority on macOS

## Status

superseded by [ADR 0030](0030-initialize-claudes-native-keychain-authority-explicitly.md)

## Context

On the company MacBook, four native Claude Code sessions were running while Distributed's usage
monitor reported an expired token. The expiry matched `~/.claude/.credentials.json`; Claude's native
Keychain item had been modified more recently. The sandbox OAuth broker writes the file, while
native macOS Claude normally updates Keychain. Separate authorities can therefore diverge. Importing
an access token into a Distributed-owned Keychain cache only postpones the problem until that
snapshot expires.

## Decision

Use Claude Code's native Keychain credential as the authority for Claude Code OAuth on macOS hosts.
Sandbox login exchanges and refreshes read and update that same authority. Guest seed files continue
to contain sentinels, not real host tokens. Linux hosts retain file-backed Claude Code credentials.
OpenCode's separate native credential authority is unchanged.

On macOS, Claude Code usage reads the native Keychain credential directly. It neither reads the
Claude credential file nor falls back to a Distributed-owned import cache. Usage remains read-only
and never refreshes OAuth credentials.

Preserve unrelated fields and the native item's access controls when updating credentials. Use
Claude's native item/profile selection rather than guessing an account from a stale file. Resolve
the same effective Claude profile for the shipped broker source, usage and diagnostics, including
`CLAUDE_CONFIG_DIR`; preserve explicit unrelated custom catalog sources. Access denied, a locked
Keychain and malformed credentials are errors, not an absent login. Preserve the broker's
generation/conflict checks and distinguish these errors from first login.

The default profile is required. Support custom-profile selection only where native source or a
controlled Claude fixture proves the mapping; otherwise report an unsupported profile visibly. Never
silently choose a default login. The shipped catalog marks native Claude authority with
`source.native: claude-code` beside its existing file mapping: macOS uses native Keychain, Linux
uses the file mapping. Explicit custom sources without that marker retain their configured file
authority; no dynamic Keychain item names are embedded in the catalog.

Preserve first login inside a sandbox when the native item is absent. Creating that item must match
native Claude's initial access policy, including trusted applications and partition IDs, without
granting broader access. Native Claude must be able to read and update the sandbox-created item
without a prompt. A node-only item is not a valid shared native credential.

Do not automatically import, overwrite or delete existing credential files or old cache items. The
native Keychain login wins when stores disagree. Doctor provides access diagnostics and an explicit
authorization repair, rather than migrating possibly stale file credentials into Keychain. Record
the required authorization and login recovery steps in an upgrading change file.

## Consequences

- Native host sessions, sandbox OAuth flows and usage readings share the same macOS credential.
- Background operations do not open authorization dialogs and never fall back to plaintext storage.
  Ordinary credential updates preserve ACLs; Distributed does not programmatically broaden access.
  macOS controls authorization explicitly granted by the operator in its own dialog.
- Node upgrades can require renewed macOS authorization. Doctor and runtime failures must make this
  visible; see
  [IDL 0018](../idl/0018-surface-claude-keychain-failures-without-background-prompts.md).
- Sandboxed topics can change the shared host Claude login, as the broker already does for its
  file-backed authority; this is not per-topic account isolation.
- Existing sandbox/file credentials can differ from the authoritative native login. Recovery uses
  that native login or an explicit supported login flow, not an automatic merge.
- Host Claude and the broker can rotate the same refresh token. Recheck the native payload's
  generation immediately before updating and refuse an observed host update as a conflict.
  Security.framework does not offer payload compare-and-swap against uncooperative external writers.
  Follow Claude's actual refresh-lock protocol if one exists; do not invent a private lock and claim
  it coordinates native Claude. Shared authority requires native Claude and the broker to recover
  each other's token rotations; payload conflict checks alone do not establish refresh
  interoperability.
- This records a new storage decision. It supersedes no existing ADR or IDL. MCP credentials and
  their topic boundary in [ADR 0010](0010-authenticate-mcp-calls-with-a-topic-credential.md) are
  unaffected.
