# Wait for definitive native Keychain completion

Status: accepted 2026-10-24, supersedes
[IDL 0018](0018-surface-claude-keychain-failures-without-background-prompts.md)

Backend identity, credential transport, dialog and update-mode requirements superseded by
[ADR 0032](../adr/0032-use-the-shared-apple-tool-for-claude-keychain-access.md). Other decisions
remain accepted.

## The Problem

Security.framework calls cannot be cancelled once submitted. A caller timeout must not report that a
write was cancelled when that write can still complete. Moving the call to another executable would
also change the identity whose Keychain access is being tested.

## Options Considered

- Keep hard native-operation cancellation as a requirement and block implementation.
- Terminate another executable or return from a goroutine while its native operation continues.
- **Run native calls in the node and wait for definitive writes; bound diagnostic responses only.**

## Rationale

The operator chose definitive completion. Native writes wait for success or failure, even when macOS
is slow. No caller deadline claims to cancel an already-submitted native write. A stalled macOS
security service can delay writes; no timeout may turn that unfinished operation into an asserted
rollback or a safe retry.

Doctor can stop waiting for a diagnostic response. An unfinished read is reported as unknown, not
cancelled, denied or verified. Keep its native call in the node's real account, effective Claude
profile and security session. Do not accumulate a new unbounded native call on every poll: reuse or
wait for the existing in-flight diagnostic observation. Completion can resolve its unknown state; a
late result must not masquerade as a newer observation.

## Retained access and visibility policy

- Use the running node's existing `daemon/diag` Unix socket for a fresh noninteractive access
  observation. Return only a safe outcome category and effective profile, never credential bytes.
  Add no public HTTP probe and do not treat cached success as current verified access.
- A doctor-process or offline installed-binary probe proves only that process's access. Unknown
  daemon context stays unknown. System LaunchDaemon placement is unsupported for this user-login
  Keychain feature.
- Background usage and sandbox credential operations never open authorization dialogs. Their
  failures use existing node/provider-login notices and usage errors; retained percentages still
  show a warning. Missing login is distinct from denied access, a locked Keychain or malformed data.
- Each producer/profile/operation owns its notice: usage read, broker read and broker write clear
  only their own condition after the corresponding success. Locked-Keychain notices clear on
  recovery, including sleep/wake transitions. A successful read never clears a write failure.
- Doctor checks and post-upgrade checks are noninteractive. An agreed repair invokes the installed
  node with prompting enabled, then verifies noninteractively through the actual daemon when
  available. Offline verification leaves daemon access unverified.
- The repair has its own interactive question, independent of update-plan approval. `--yes`, closed
  input and unattended operation never authorize implicitly. Doctor's update flow offers only this
  repair through existing repair machinery, not a general automatic repair pass.
- Prompt only in a usable interactive desktop context. SSH/headless runs retain the finding and
  explain that authorization needs a logged-in desktop session. Denial, cancellation and refusal
  remain visible with the manual command. Another logged-in GUI user alone proves no usable dialog.
- Preserve existing ACLs during credential updates. Distributed does not programmatically broaden
  authorization; macOS controls grants made through its dialog. Do not promise durable access from a
  temporary grant. Do not rewrite a live token just to test write permission; reads prove only
  reads, actual broker writes establish write success or report their failure.

## Notes

- Implements [ADR 0030](../adr/0030-initialize-claudes-native-keychain-authority-explicitly.md).
- Never place credential payloads in diagnostics, notices, logs or errors.
- Neither a separately authorized helper nor an imported token cache substitutes for the installed
  node's access. Native creation policy and native Claude interoperability remain independent
  requirements; this completion decision does not waive them.
