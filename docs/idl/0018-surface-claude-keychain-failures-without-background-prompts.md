# Surface Claude Keychain failures without background prompts

Status: superseded by [IDL 0041](0041-wait-for-definitive-native-keychain-completion.md)

## The Problem

Claude Keychain failures must remain visible at runtime and after upgrades without background
operations opening authorization dialogs or reporting another process's access as the daemon's.

## Options Considered

- Probe Keychain from doctor itself.
- Only print a manual authorization command when access fails.
- **Probe through the installed node and offer an explicit authorization step when access fails.**
- Allow background polls or broker operations to open authorization dialogs.

## Rationale

macOS authorization can depend on executable identity and security-session context. A successful
doctor or `security` command read does not prove that the running node has access. Doctor remains
pure Go and uses the installed node's diagnostic entrypoint. Resolve the node's actual account,
effective credential environment and Claude profile, rather than substituting the doctor's shell
environment. Verify the running daemon's access through its existing `daemon/diag` Unix socket. Its
report performs a fresh, bounded, noninteractive native read and returns only a safe outcome
category and profile, never credential bytes. Do not add a public HTTP probe or trust cached success
as current access. An offline process probe reports only that process's access. Unknown context
cannot produce a verified-daemon-access pass. System LaunchDaemon placement is unsupported for this
user-login Keychain feature and is reported explicitly.

The operator chose an explicit authorization offer rather than manual-only recovery. Doctor's normal
check and post-upgrade check remain noninteractive probes. An agreed repair invokes the installed
node with prompting enabled, then repeats a noninteractive check in the actual daemon context when
available. Otherwise report only offline-process verification and leave daemon access unverified.
Declining, denial or cancellation leaves the failure visible and supplies a manual command.
Unattended operation never implicitly consents to macOS authorization. Distributed does not
programmatically replace or broaden ACLs; macOS controls authorization granted by the operator in
its dialog. Do not promise durable access when the operator granted only temporary access. Offer
prompting only in an interactive logged-in desktop context. For SSH/headless runs retain the finding
and explain that authorization needs a logged-in desktop session, rather than calling it a denial.
An unrelated logged-in GUI session alone is not evidence that this command can display a usable
dialog.

The repair has its own interactive question, independent of update-plan approval; `--yes` and
closed/noninteractive input cannot grant this consent. Doctor's update command reports its
post-update findings and offers only this repair through existing repair machinery when an
interactive desktop context is available. A normal check reports the finding and repair; an explicit
fix can offer the same consent-gated action. No general automatic repair pass is added after
upgrades.

Runtime usage and sandbox credential operations run without prompts. Their failures use existing
node/provider-login notices and usage error reporting. A warning remains visible even when old usage
readings are retained. A successful read cannot clear an outstanding write failure: clear each
producer's failure only after that producer's corresponding operation succeeds. Key conditions by
producer, effective profile/grant and operation: usage read, broker read and broker write each own
their notice key and clear only that key. Locked Keychain is a runtime notice and clears after
access recovers, including sleep/wake transitions. Absence of a credential is reported as not logged
in, not as a permissions failure.

## Notes

- Implements [ADR 0013](../adr/0013-use-claudes-native-keychain-authority-on-macos.md).
- Never return credential payloads from probes or include tokens in errors, logs or notices.
- Do not rewrite a live credential merely to test write access. Report read access honestly; actual
  broker writes establish write success or report their failure.
- Neither a separate helper executable's authorization nor a copied token cache is a substitute for
  authorization of the installed node.
