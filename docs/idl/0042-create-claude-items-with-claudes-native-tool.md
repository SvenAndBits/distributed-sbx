# Create Claude items with Claude's native tool

Status: superseded by
[ADR 0032](../adr/0032-use-the-shared-apple-tool-for-claude-keychain-access.md)

## The Problem

An item created by the node's Security.framework call receives the node's code-hash partition.
Trusting `/usr/bin/security` in its application ACL does not change that partition. In a modern
Keychain, Claude's native tool cannot read that item. Legacy temporary stores did not enforce this
distinction and therefore gave insufficient interoperability evidence.

## Options Considered

- Keep the C-only creation path that fails modern-Keychain interoperability.
- Reconstruct Apple's creator-dependent partition policy in Distributed.
- **Use Claude's own `/usr/bin/security` mechanism for first-item creation.**

## Rationale

The operator chose the native tool for creation. It produces the creator-dependent access policy
Claude expects, rather than approximating that policy through a different executable's native API.
Use the tool only for explicit foreground initialization; ordinary credential reads and updates
remain under the node's identity and require its own authorization. Creation through a trusted tool
does not establish that the node can read or update the resulting item.

Pass credential content only through stdin, never argv, environment values, logs or diagnostics.
Invoke the known native executable directly, not through a shell. Creation must not overwrite an
existing item, broaden its ACL, or change the operator's Keychain search list. Keep ownership-scoped
cleanup and conflict checks.

The operator subsequently chose explicit initialization: the user-invoked authorization action may
create a missing item and show macOS dialogs. Automatic operations must not invoke creation, even
after an unlocked preflight. Locked stores and denied access remain visible failures; usage polls
and automatic sandbox operations never open authorization dialogs. Keep modern-Keychain and real
native-Claude compatibility checks, distinguishing this deliberate initialization from background
reads and updates.

## Notes

- Implements the authority decision in
  [ADR 0030](../adr/0030-initialize-claudes-native-keychain-authority-explicitly.md).
- Retains the definitive-completion and consent policy in
  [IDL 0041](0041-wait-for-definitive-native-keychain-completion.md).
- Native creation compatibility does not replace the running node's own diagnostic access result and
  does not waive shared-refresh interoperability.
